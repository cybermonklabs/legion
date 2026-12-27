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
	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
)

func retryWindow(initial int) time.Duration {
	return min(retry.Delay(initial), periodCap) + min(retry.Delay(initial+1), periodCap) + retryMargin
}

const retryMargin = periodCap + passMargin

type eventAttempt struct {
	number int
	at     time.Time
}

func countRetries(p *audit.RetryProgress, attempts []eventAttempt, named []time.Time) {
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

type retryObserver struct {
	conn      *pgx.Conn
	store     string
	names     func(line string) bool
	eventID   int64
	startedAt time.Time
}

func newRetryObserver(t testing.TB, database, store string, names func(line string) bool) *retryObserver {
	t.Helper()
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

func (o *retryObserver) beginStart(t testing.TB) {
	t.Helper()
	if err := o.conn.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&o.startedAt); err != nil {
		t.Fatal(err)
	}
}

func (o *retryObserver) track(t testing.TB, issue string) {
	t.Helper()
	if err := o.conn.QueryRow(testwait.Context(t), `select id from events where issue_key = $1 and type = 'comment.created'`, issue).Scan(&o.eventID); err != nil {
		t.Fatalf("identify the driven role-routed comment's event on %s: %v", issue, err)
	}
}

func (o *retryObserver) holdUntil(t testing.TB, proof []audit.RetryProgress, namedAt time.Time) (time.Time, bool) {
	t.Helper()
	if !namedAt.IsZero() {
		if len(proof) == 1 && proof[0].Initial > 0 {
			return namedAt.Add(retryWindow(proof[0].Initial)), true
		}
		return time.Time{}, false
	}
	if o.eventID == 0 {
		return time.Time{}, false
	}
	var due *time.Time
	if err := o.conn.QueryRow(testwait.Context(t), `select next_attempt_at from events where id = $1`, o.eventID).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if due == nil {
		return time.Time{}, false
	}
	return due.Add(retryMargin), true
}

func (o *retryObserver) baseline(t testing.TB, output string) []audit.RetryProgress {
	t.Helper()
	namedAt, err := namingMoment(output, o.store, o.names)
	if err != nil {
		t.Fatal(err)
	}
	proof := audit.RetryProgress{EventID: o.eventID, NamedAt: namedAt.Format(time.RFC3339Nano)}
	return o.read(t, []audit.RetryProgress{proof}, output)
}

func (o *retryObserver) read(t testing.TB, proof []audit.RetryProgress, output string) []audit.RetryProgress {
	t.Helper()
	if len(proof) != 1 || o.eventID == 0 {
		return proof
	}
	p := &proof[0]
	p.EventID = o.eventID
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
	countRetries(p, attempts, named)
	return proof
}

type retryKind int

const (
	noRetry retryKind = iota
	outboxRetry
	redeliveryRetry
)

var eventRetries = map[string]retryKind{
	"role-routed-outbox":   outboxRetry,
	"ci-verification-read": noRetry,
	"ci-state-recreated":   noRetry,
	"ci-copy-reference":    redeliveryRetry,
	"reconnect":            noRetry,
}

func repeatedEventsReaching(t testing.TB, list storesites.List, process string, settings storesites.Settings, store string) []string {
	t.Helper()
	var repeated []string
	for _, site := range list.Sites {
		if site.Store != store {
			continue
		}
		for _, reach := range reachesOf(site, process, settings) {
			event, isEvent := strings.CutPrefix(reach.By, storesites.ByEvent)
			if reach.Use != storesites.UseOpen || !isEvent {
				continue
			}
			kind, known := eventRetries[event]
			if !known {
				t.Fatalf("the rig knows no retry behavior of event %s of %s", event, process)
			}
			if kind != noRetry && !slices.Contains(repeated, event) {
				repeated = append(repeated, event)
			}
		}
	}
	slices.Sort(repeated)
	return repeated
}

func retryDescription(event string) string {
	if eventRetries[event] == redeliveryRetry {
		return fmt.Sprintf("event:%s: two redeliveries after naming, each a MSG.GET of the missing store the hub sees", event)
	}
	return fmt.Sprintf("event:%s: two persisted retries of the same event after naming, each after a line of its own that names the missing store", event)
}

type retryWatch interface {
	beginStart(t testing.TB)
	baseline(t testing.TB, output string) []audit.RetryProgress
	read(t testing.TB, proof []audit.RetryProgress, output string) []audit.RetryProgress
	holdUntil(t testing.TB, proof []audit.RetryProgress, namedAt time.Time) (time.Time, bool)
	close()
}

func (c *cluster) watchRetries(t testing.TB, acc *runAccount, marks []int, r run, database string) retryWatch {
	t.Helper()
	if len(r.retryEvents) == 0 {
		return nil
	}
	kind := eventRetries[r.retryEvents[0]]
	for _, event := range r.retryEvents[1:] {
		if eventRetries[event] != kind {
			t.Fatalf("the events %v that open %s again retry in more than one way", r.retryEvents, r.lacks)
		}
	}
	switch kind {
	case outboxRetry:
		return newRetryObserver(t, database, r.lacks, r.names)
	case redeliveryRetry:
		return newRedeliveryObserver(c, acc, marks, r.lacks, r.names)
	}
	t.Fatalf("the events %v that open %s again do not retry", r.retryEvents, r.lacks)
	return nil
}

const relayRedeliveryMax = min(30*time.Second, periodCap)

type redeliveryObserver struct {
	store     string
	names     func(line string) bool
	ingress   func(t testing.TB) []streamObservation
	startedAt time.Time
}

func newRedeliveryObserver(c *cluster, acc *runAccount, marks []int, store string, names func(line string) bool) *redeliveryObserver {
	return &redeliveryObserver{store: store, names: names, ingress: func(t testing.TB) []streamObservation {
		observations, _ := c.streamIngress(t, marks, acc)
		return observations
	}}
}

func (o *redeliveryObserver) close() {}

func (o *redeliveryObserver) beginStart(testing.TB) { o.startedAt = time.Now() }

func (o *redeliveryObserver) holdUntil(_ testing.TB, proof []audit.RetryProgress, namedAt time.Time) (time.Time, bool) {
	if namedAt.IsZero() || len(proof) != 1 || proof[0].Initial == 0 {
		return time.Time{}, false
	}
	return namedAt.Add(2*relayRedeliveryMax + retryMargin), true
}

func (o *redeliveryObserver) baseline(t testing.TB, output string) []audit.RetryProgress {
	t.Helper()
	lines, err := relayNamingLines(output, o.names)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) == 0 {
		t.Fatal("no naming line of the relay with its time and stream sequence")
	}
	return o.read(t, []audit.RetryProgress{{NamedAt: lines[0].at.Format(time.RFC3339Nano)}}, output)
}

func (o *redeliveryObserver) read(t testing.TB, proof []audit.RetryProgress, output string) []audit.RetryProgress {
	t.Helper()
	if len(proof) != 1 {
		return proof
	}
	lines, err := relayNamingLines(output, o.names)
	if err != nil {
		t.Fatal(err)
	}
	var gets []time.Time
	for _, observation := range o.ingress(t) {
		if observation.subject == "$JS.API.STREAM.MSG.GET."+o.store && !observation.at.Before(o.startedAt) {
			gets = append(gets, observation.at)
		}
	}
	slices.SortFunc(gets, time.Time.Compare)
	countRedeliveries(&proof[0], gets, lines)
	return proof
}

type relayNamingLine struct {
	at  time.Time
	seq int64
}

func relayNamingLines(output string, names func(line string) bool) ([]relayNamingLine, error) {
	var lines []relayNamingLine
	for line := range strings.Lines(output) {
		if !names(line) {
			continue
		}
		var entry struct {
			Time      time.Time `json:"time"`
			StreamSeq int64     `json:"stream_seq"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Time.IsZero() {
			return nil, fmt.Errorf("parse the relay's missing-store line: %v: %s", err, line)
		}
		lines = append(lines, relayNamingLine{at: entry.Time, seq: entry.StreamSeq})
	}
	return lines, nil
}

func countRedeliveries(p *audit.RetryProgress, gets []time.Time, named []relayNamingLine) {
	p.StreamSeq, p.Initial, p.Failures, p.Ordinals = 0, 0, 0, nil
	p.Final = len(gets)
	if len(named) == 0 {
		return
	}
	p.StreamSeq = named[0].seq
	for i, at := range gets {
		switch {
		case !at.After(named[0].at):
			p.Initial = i + 1
		case p.Initial > 0:
			p.Failures++
			p.Ordinals = append(p.Ordinals, i+1)
		}
	}
}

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

func namedSince(output string, names func(line string) bool, at time.Time) ([]time.Time, error) {
	named, err := namingMoments(output, names)
	return slices.DeleteFunc(named, func(moment time.Time) bool { return moment.Before(at) }), err
}

func lineTime(line string) (time.Time, error) {
	var entry struct {
		Time time.Time `json:"time"`
	}
	if json.Unmarshal([]byte(line), &entry) == nil && !entry.Time.IsZero() {
		return entry.Time, nil
	}
	timestamp, _, _ := strings.Cut(strings.TrimPrefix(line, "time="), " ")
	return time.Parse(time.RFC3339Nano, timestamp)
}

func namingMoments(output string, names func(line string) bool) ([]time.Time, error) {
	var named []time.Time
	for line := range strings.Lines(output) {
		if !names(line) {
			continue
		}
		at, err := lineTime(line)
		if err != nil {
			return nil, fmt.Errorf("parse the missing-store naming line's time: %w: %s", err, line)
		}
		named = append(named, at)
	}
	return named, nil
}
