package sweep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The sweep's backoff of one delivery and its window, as Dispatch's sweep keeps them
// (internal/dispatch/redeliver, sweep.go), so a record either sweep wrote reads the same to both.
const (
	// firstBackoff and maxBackoff bound the wait between two requests for one delivery: 2, 4, 8,
	// 16 and 32 minutes, then 60 each time.
	firstBackoff = 2 * time.Minute
	maxBackoff   = time.Hour
	// cursorOverlap is how far before its cursor a pass starts, for the clock skew between
	// processes and the minute an index entry is keyed to.
	cursorOverlap = 2 * time.Minute
	// strayMargin is how far before now an index entry no record names must be keyed before a
	// pass deletes it: an entry is written before the record that names it.
	strayMargin = cursorOverlap + time.Minute
	// claimDeadline is how long a claim Dispatch's sweep wrote stands (its claimDeadline, three
	// of its 20-second request bounds): a live one is left to its claimant, and a void one is
	// decided from the record as it was before the claim. The intake sweep writes no claim, since
	// its lease keeps it to one process.
	claimDeadline = time.Minute
	// keptReason is the expired_reason of a delivery given up at the keep, Dispatch's words.
	keptReason = "GitHub keeps a delivery 72 hours"
)

// backoff is the pause after tries requests for one delivery: 2, 4, 8, 16, 32, then 60 minutes.
// The next request is due nine tenths of it after the request (nextDue), so the pass that many
// intervals on, which comes more than nine tenths of an interval after the one before, makes it.
func backoff(tries int) time.Duration {
	wait := firstBackoff
	for i := 1; i < tries && wait < maxBackoff; i++ {
		wait *= 2
	}
	return min(wait, maxBackoff)
}

// nextDue is when the request after tries requests made at at is due.
func nextDue(at time.Time, tries int) time.Time {
	return at.Add(backoff(tries) * 9 / 10)
}

// passLine is what one pass writes in its PassLine.
type passLine struct {
	started   time.Time
	since     time.Time
	listed    int
	asked     []askedDelivery
	refused   []refusedDelivery
	left      []leftDelivery
	gaveUp    int
	complete  bool
	waitUntil time.Time
}

// askedDelivery is a delivery a pass asked GitHub to send again, with the next_attempt_at its
// record held, the moment it was due at; none for its first request.
type askedDelivery struct {
	ID            int64     `json:"id"`
	GUID          string    `json:"guid"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitzero"`
}

// refusedDelivery is a redelivery request refused: GitHub's status, and the code of Cipher's
// proxy where the proxy refused it; neither for a request that got no answer.
type refusedDelivery struct {
	ID     int64  `json:"id"`
	GUID   string `json:"guid"`
	Status int    `json:"status,omitempty"`
	Code   string `json:"code,omitempty"`
}

// leftDelivery is a delivery a pass left for a later one, due at DueAt.
type leftDelivery struct {
	ID    int64     `json:"id"`
	GUID  string    `json:"guid"`
	DueAt time.Time `json:"due_at"`
}

// write writes the pass's PassLine, with err where the pass failed.
func (l *passLine) write(logger *slog.Logger, err error) {
	attrs := []any{
		"started_at", l.started.Format(time.RFC3339Nano),
		"listed", l.listed,
		"asked", nonNil(l.asked),
		"refused", nonNil(l.refused),
		"left", nonNil(l.left),
		"gave_up", l.gaveUp,
		"complete", l.complete,
	}
	if !l.since.IsZero() {
		attrs = append(attrs, "since", l.since.Format(time.RFC3339Nano))
	}
	if !l.waitUntil.IsZero() {
		attrs = append(attrs, "wait_until", l.waitUntil.Format(time.RFC3339Nano))
	}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	logger.Info(PassLine, attrs...)
}

// nonNil is items, or an empty list for none, so the line holds [] rather than null.
func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

// sweep is one pass under the lease: the listing back to its window, the records the index says
// are due, a decision for each failed delivery, and the cursor once every delivery is decided.
func (s *Sweeper) sweep(ctx context.Context) (report Report, err error) {
	now := s.config.Clock.Now().UTC()
	line := &passLine{started: now}
	defer func() { line.write(s.logger, err) }()
	cursor, cursorRevision, err := s.readCursor()
	if err != nil {
		return Report{}, err
	}
	since, floor := window(cursor, cursorRevision != 0, now)
	line.since = since
	listed, err := s.list(ctx, since)
	if held, ok := asLimited(err); ok {
		line.waitUntil = held.until
		return Report{WaitUntil: held.until}, nil
	}
	if err != nil {
		return Report{}, err
	}
	attempts := map[string][]delivery{}
	var order []string
	for _, d := range listed {
		if len(d.GUID) > guidLimit {
			s.logger.Error("intake sweep left out a delivery whose GUID exceeds its byte limit", "id", d.ID, "guid", shown(d.GUID), "guid_bytes", len(d.GUID), "limit", guidLimit)
			continue
		}
		if _, seen := attempts[d.GUID]; !seen {
			order = append(order, d.GUID)
		}
		attempts[d.GUID] = append(attempts[d.GUID], d)
		if d.Status != "OK" {
			line.listed++
		}
	}
	recovered, err := s.recoverIndex(ctx, attempts, now, cursorRevision != 0 && !cursor.Indexed)
	if err != nil {
		return report, err
	}
	due, indexed, err := s.due(ctx, attempts, floor, now)
	if err != nil {
		return report, err
	}
	complete := recovered && indexed
	for _, open := range due {
		order = append(order, open.guid)
		attempts[open.guid] = []delivery{open.record.Delivery}
	}
	for _, guid := range order {
		if refused := s.config.Records.RefusesWrite(PendingKey(now, guid)); refused != nil {
			s.logger.Warn("intake sweep left out a delivery whose GUID the bucket cannot key", "guid", shown(guid), "error", shown(refused.Error()))
			continue
		}
		err := s.decide(ctx, guid, attempts[guid], now, line, &report)
		if held, ok := asLimited(err); ok {
			line.waitUntil, report.WaitUntil = held.until, held.until
			return report, nil
		}
		switch {
		case errors.Is(err, errNotWritten):
			complete = false
		case err != nil:
			return report, err
		}
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if complete {
		complete, err = s.writeCursor(ctx, now, cursorRevision)
	}
	line.complete = complete
	return report, err
}

// window resumes listing at the last complete pass's start less the clock-skew overlap.
// With no cursor it reads every page GitHub retains. The due index has its own retention floor.
func window(cursor cursorRecord, found bool, now time.Time) (since, floor time.Time) {
	floor = now.Add(-Keep)
	if !found {
		return time.Time{}, floor
	}
	since = cursor.At.Add(-cursorOverlap)
	if since.After(floor) {
		floor = since
	}
	return since, floor
}

// decide records the newest listed result before deciding whether another request is due.
// A closed record is sticky; an older overlapping failure cannot reopen it or replace a newer
// retained attempt. Accepted requests are not successful deliveries.
func (s *Sweeper) decide(ctx context.Context, guid string, attempts []delivery, now time.Time, line *passLine, report *Report) error {
	newest := attempts[0]
	current, revision, err := s.readRecord(guid)
	if errors.Is(err, errUnreadable) {
		s.logger.Error("intake sweep left out a delivery whose record does not read; the pass stays incomplete", "guid", guid, "error", err.Error())
		return errNotWritten
	}
	if err != nil {
		return err
	}
	if current.closed() {
		return nil
	}
	if revision == 0 && newest.Status == "OK" {
		return nil
	}
	if current.Delivery.GUID != "" && newerAttempt(current.Delivery, newest) {
		newest = current.Delivery
	}
	if current.InFlight {
		if ends := current.ClaimedAt.Add(claimDeadline); now.Before(ends) {
			line.left = append(line.left, leftDelivery{ID: newest.ID, GUID: guid, DueAt: ends})
			if current.Pending == "" {
				if err := s.putPending(guid, PendingKey(ends, guid)); err != nil {
					return err
				}
			}
			// A listed result cannot pass behind the cursor while the claimant can still
			// overwrite it. Its entry brings the record back when the claim ends.
			if newerAttempt(newest, current.Delivery) {
				return errNotWritten
			}
			return nil
		}
		current.InFlight, current.ClaimedAt = false, time.Time{}
	}
	requests := current.Attempts + current.Refusals
	first := firstDeliveredAt(current, attempts)
	if newest.Status == "OK" {
		next := current
		next.Delivered, next.FirstDeliveredAt, next.Delivery = true, first, newest
		_, _, err := s.writeRecord(ctx, guid, &next, revision, now)
		return err
	}
	if !now.Before(first.Add(Keep)) {
		next := current
		next.FirstDeliveredAt, next.Expired, next.ExpiredReason = first, true, keptReason
		_, written, err := s.writeRecord(ctx, guid, &next, revision, now)
		if written {
			line.gaveUp++
			report.GaveUp++
			s.logger.Error(GaveUpLine, "sender_id", guid, "delivered_at", first.Format(time.RFC3339),
				"delivery_id", newest.ID, "event", shown(newest.Event), "action", shown(newest.Action),
				"requests", requests, "reason", keptReason)
		}
		return err
	}
	if revision != 0 && (current.Pending == "" || newerAttempt(newest, current.Delivery) || !first.Equal(current.FirstDeliveredAt)) {
		current.Delivery, current.FirstDeliveredAt = newest, first
		indexed, _, err := s.writeRecord(ctx, guid, &current, revision, now)
		if err != nil {
			return err
		}
		revision = indexed
	}
	if now.Before(current.NextAttemptAt) {
		line.left = append(line.left, leftDelivery{ID: newest.ID, GUID: guid, DueAt: current.NextAttemptAt})
		return nil
	}
	return s.ask(ctx, guid, current, revision, newest, first, requests, line, report)
}

// ask sends one redelivery request for newest, at RedeliveryPace after this sweeper's last, and
// records GitHub's answer over revision.
func (s *Sweeper) ask(ctx context.Context, guid string, current record, revision uint64, newest delivery, first time.Time, requests int, line *passLine, report *Report) error {
	if err := s.pace(ctx); err != nil {
		return err
	}
	target := s.apiBase() + "/app/hook/deliveries/" + strconv.FormatInt(newest.ID, 10) + "/attempts"
	answered, err := s.call(ctx, http.MethodPost, target)
	if _, ok := asLimited(err); ok {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	at := s.config.Clock.Now().UTC()
	next := current
	next.LastAttemptAt = at
	next.NextAttemptAt = nextDue(at, requests+1)
	next.FirstDeliveredAt = first
	next.Delivery = newest
	if err == nil && answered.status == http.StatusAccepted {
		next.Attempts++
		report.Asked++
		line.asked = append(line.asked, askedDelivery{ID: newest.ID, GUID: guid, NextAttemptAt: current.NextAttemptAt})
	} else {
		next.Refusals++
		report.Asked++
		report.Refused++
		refusal := refusedDelivery{ID: newest.ID, GUID: guid, Status: answered.status, Code: answered.header.Get(cipherCodeHeader)}
		line.refused = append(line.refused, refusal)
		attrs := []any{"sender_id", guid, "delivery_id", newest.ID, "status", refusal.Status, "code", refusal.Code,
			"next_attempt_at", next.NextAttemptAt.Format(time.RFC3339)}
		if err != nil {
			attrs = append(attrs, "error", err.Error())
		} else {
			attrs = append(attrs, "message", shown(responseMessage(answered.body)))
		}
		s.logger.Error(RefusedLine, attrs...)
	}
	_, _, err = s.writeRecord(ctx, guid, &next, revision, at)
	return err
}

// newerAttempt orders results by provider time, then the exact attempt id for equal timestamps.
func newerAttempt(a, b delivery) bool {
	return a.DeliveredAt.After(b.DeliveredAt) || a.DeliveredAt.Equal(b.DeliveredAt) && a.ID > b.ID
}

// pace waits until RedeliveryPace has passed since this sweeper's last redelivery request.
func (s *Sweeper) pace(ctx context.Context) error {
	if !s.lastAsked.IsZero() {
		if wait := s.lastAsked.Add(RedeliveryPace).Sub(s.config.Clock.Now()); wait > 0 {
			if err := s.config.Clock.Sleep(ctx, wait); err != nil {
				return err
			}
		}
	}
	s.lastAsked = s.config.Clock.Now()
	return nil
}

// firstDeliveredAt is the oldest failed attempt the sweep has seen for a delivery: the record's
// and the attempts listed now, whichever is older, as Dispatch's sweep reads it.
func firstDeliveredAt(current record, attempts []delivery) time.Time {
	first := current.FirstDeliveredAt
	if first.IsZero() {
		first = current.Delivery.DeliveredAt
	}
	for _, attempt := range attempts {
		if attempt.Status == "OK" {
			continue
		}
		if first.IsZero() || attempt.DeliveredAt.Before(first) {
			first = attempt.DeliveredAt
		}
	}
	return first
}

// shownRunes is how much of GitHub's text a line shows.
const shownRunes = 256

// shown is text, GitHub's, as a line shows it: whole up to shownRunes runes, and past that its
// first shownRunes runes and its size.
func shown(text string) string {
	runes := 0
	for at := range text {
		if runes == shownRunes {
			return text[:at] + fmt.Sprintf("… (%d bytes)", len(text))
		}
		runes++
	}
	return text
}

// apiBase is the API base with no slash at its end.
func (s *Sweeper) apiBase() string { return strings.TrimRight(s.config.APIBase, "/") }
