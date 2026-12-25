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

// retryProgress is what a start that lacks its store showed of the retries after its naming line:
// the outbox's attempts of the driven event (EventID), or the relay's reads of the copy reference
// at a stream sequence of the notification stream (StreamSeq).
type retryProgress struct {
	EventID   int64  `json:"event_id,omitempty"`
	StreamSeq int64  `json:"reference_stream_seq,omitempty"`
	Initial   int    `json:"initial_attempts"`
	Final     int    `json:"final_attempts"`
	Failures  int    `json:"missing_store_retries"`
	NamedAt   string `json:"naming_line_at"`
	Ordinals  []int  `json:"retry_attempt_ordinals"`
}

func (p retryProgress) complete() bool {
	return (p.EventID != 0 || p.StreamSeq != 0) && p.Initial > 0 && p.Final >= p.Initial+2 && p.Failures >= 2
}

// retryWindow is how long after its naming attempt, attempt number initial, the driven event's
// next two retries are due at the latest: the outbox's delays after that attempt and after the next
// (retry.Delay, at most periodCap under the rig's timing setting), and retryMargin for its
// publisher's pass. A restart inherits the event's attempts, so a later start waits out the delays
// of later attempts.
func retryWindow(initial int) time.Duration {
	return min(retry.Delay(initial), periodCap) + min(retry.Delay(initial+1), periodCap) + retryMargin
}

// retryMargin is how late after it is due the rig still waits for a retry: periodCap, the longest
// a periodic pass of the process is apart under the rig's timing setting, should the retry wait for
// one, and passMargin for its answer.
const retryMargin = periodCap + passMargin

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

// holdUntil is, before the naming line, when the outbox's next attempt of the driven event is due,
// on the database's clock, and retryMargin: a restart names the store only at that attempt, which
// the first start's attempts may have put past the window. After it, it is when the next two retries
// after the naming attempt are due at the latest (retryWindow), which a restart inherits.
func (o *retryObserver) holdUntil(t testing.TB, proof []retryProgress, namedAt time.Time) (time.Time, bool) {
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

func (o *retryObserver) baseline(t testing.TB, output string) []retryProgress {
	t.Helper()
	namedAt, err := namingMoment(output, o.store, o.names)
	if err != nil {
		t.Fatal(err)
	}
	proof := retryProgress{EventID: o.eventID, NamedAt: namedAt.Format(time.RFC3339Nano)}
	return o.read(t, []retryProgress{proof}, output)
}

// read counts the retries of the driven event in this start, whose output is output.
func (o *retryObserver) read(t testing.TB, proof []retryProgress, output string) []retryProgress {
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
	p.count(attempts, named)
	return proof
}

// retryKind is how an event the rig drives opens its store again after a try that found it missing,
// and so what a run that lacks the store holds for after its naming line: the outbox's attempts,
// which Dispatch's database records (retryObserver), the relay's redeliveries of a copy reference
// it could not resolve, each a MSG.GET of the store the hub sees (redeliveryObserver), or none.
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

// repeatedEventsReaching are the events that reach process's open of store under settings and that
// it retries (eventRetries), sorted: the retries a run that lacks store waits for. It fails t on an
// event the rig knows no retry behavior of.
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

// retryWatch is what a run that lacks its store reads, after the naming line, of the retries of the
// event that opens the store again: retryObserver for the outbox's, redeliveryObserver for the
// relay's.
type retryWatch interface {
	beginStart(t testing.TB)
	baseline(t testing.TB, output string) []retryProgress
	read(t testing.TB, proof []retryProgress, output string) []retryProgress
	// holdUntil is how long the start must run for the retries the run waits for: before the naming
	// line (namedAt zero), for the retry that names the store; after it, for the next two retries
	// after the naming attempt of proof. It answers false where it knows of none.
	holdUntil(t testing.TB, proof []retryProgress, namedAt time.Time) (time.Time, bool)
	close()
}

// watchRetries is the watch of the retries of r's retryEvents, by the one kind they retry in
// (eventRetries), on acc's members' traces since marks or on database, Dispatch's: nil where r
// names none.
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

// relayRedeliveryMax is the longest delay before the relay's next redelivery of a reference it could
// not resolve: cmd/listener's relayNakDelayMax, 30 s, at most periodCap under the rig's timing
// setting.
const relayRedeliveryMax = min(30*time.Second, periodCap)

// redeliveryObserver reads each MSG.GET of store that the run's process sent, at the time its member
// traced it (streamIngress), so a hold after the naming line counts the relay's redeliveries of a
// copy reference it could not resolve, each of which reads store again. A member traces a request
// before it answers it, and the relay names the store only once the answer comes, so the GET whose
// failure a naming line names was traced before that line; the time a subscriber of the subject
// took it could come after.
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

// holdUntil is, after the naming line, when the relay's next two redeliveries are due at the
// latest. Before it, it knows no time: the session's consumer, which the rig does not read, holds
// when the reference comes again.
func (o *redeliveryObserver) holdUntil(_ testing.TB, proof []retryProgress, namedAt time.Time) (time.Time, bool) {
	if namedAt.IsZero() || len(proof) != 1 || proof[0].Initial == 0 {
		return time.Time{}, false
	}
	return namedAt.Add(2*relayRedeliveryMax + retryMargin), true
}

func (o *redeliveryObserver) baseline(t testing.TB, output string) []retryProgress {
	t.Helper()
	lines, err := relayNamingLines(output, o.names)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) == 0 {
		t.Fatal("no naming line of the relay with its time and stream sequence")
	}
	return o.read(t, []retryProgress{{NamedAt: lines[0].at.Format(time.RFC3339Nano)}}, output)
}

func (o *redeliveryObserver) read(t testing.TB, proof []retryProgress, output string) []retryProgress {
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
	proof[0].countRedeliveries(gets, lines)
	return proof
}

// relayNamingLine is a line of the relay's JSON output that names the missing store: its time and
// the stream sequence of the reference it could not resolve.
type relayNamingLine struct {
	at  time.Time
	seq int64
}

// relayNamingLines is each line of output that names a store with names, in order, as the listener
// writes it through slog's JSON handler; a naming line in another form fails to parse.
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

// countRedeliveries sets p from the MSG.GETs of the store the members traced in this start, in the
// order of their trace times, and the relay's naming lines. The naming attempt (Initial) is the last
// GET at or before the first naming line, whose failure that line names, and the reference's stream
// sequence identifies it (StreamSeq); each later GET is a redelivery of that reference, the run's
// one (ciCopyReference), that read the store again (Failures). A start whose GETs come with no
// naming line names nothing and counts none.
func (p *retryProgress) countRedeliveries(gets []time.Time, named []relayNamingLine) {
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

// namedSince is when each line of output that names a store with names was written, from at on.
func namedSince(output string, names func(line string) bool, at time.Time) ([]time.Time, error) {
	named, err := namingMoments(output, names)
	return slices.DeleteFunc(named, func(moment time.Time) bool { return moment.Before(at) }), err
}

// lineTime is when a process wrote line: Dispatch through slog's text handler, the listeners through
// its JSON handler.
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

// namingMoments is the time of each line of output that names a store with names, in order; a naming
// line with no time a process writes (lineTime) fails to parse.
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
