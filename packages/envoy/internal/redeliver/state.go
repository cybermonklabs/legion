package redeliver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// The sweep's state is the NATS KV bucket OpenState opens, and this file is the layer that reads
// and writes it: the record one delivery's memory is kept as and what a sweeper asks of it, the
// cursor record, the read and the write of each, the scan of every record the bucket holds, and
// what tells a lost compare-and-set from a refusal. It decides nothing about a delivery -- that is
// sweep.go -- and keys no entry by the minute it is next due, which is index.go.

type record struct {
	Attempts int `json:"attempts"`
	// Refusals counts redelivery requests GitHub refused. Attempts and Refusals add up to the
	// requests made for the delivery.
	Refusals int `json:"refusals"`
	// LastAttemptAt is when the last request was made, accepted or refused.
	LastAttemptAt time.Time `json:"last_attempt_at,omitzero"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitzero"`
	// FirstDeliveredAt is the oldest failed attempt the sweep has seen for the delivery, kept as
	// the minimum on every write; the delivery expires 72 hours after it.
	FirstDeliveredAt time.Time `json:"first_delivered_at,omitzero"`
	// Delivered is GitHub having recorded an OK attempt for the delivery: nothing more is asked.
	Delivered bool `json:"delivered,omitempty"`
	// Expired is the sweep having stopped asking for an undelivered delivery, for ExpiredReason.
	Expired       bool   `json:"expired,omitempty"`
	ExpiredReason string `json:"expired_reason,omitempty"`
	// Delivery is the attempt the last request, or the claim in flight, named. A refused request
	// adds no attempt to GitHub's log, so this is how a sweep asks again for a delivery its listing
	// no longer returns.
	Delivery githubapp.Delivery `json:"delivery"`
	// Seen is GitHub's id of the newest failed attempt a sweep has decided the delivery from, so
	// a sweep can tell a failed attempt of it that no sweep decided the delivery from
	// (decidedFrom), which is how it measures GitHub's lateness (lateness). A record an older build
	// wrote holds none.
	Seen int64 `json:"seen,omitempty"`
	// Awaiting is when the last request was made, while no sweep has read GitHub's answer to it.
	// The answer is a new attempt of the delivery: a failed one is in the sweep's own listing of
	// failed attempts, but an OK one only in GitHub's listing of OK attempts, which a sweep reads
	// for it (Sweep). Zero once a sweep has read the answer, or has read back past this moment
	// once the next request is due and found none (decide).
	Awaiting time.Time `json:"awaiting,omitzero"`
	// Unanswered is when a sweep began the read of GitHub's OK attempts that found no answer to the
	// request Awaiting names while the next request was not due. The record then needs no sweep
	// before that request is due (attention), when a sweep reads back to Awaiting once more, and it
	// is read for no more until then (awaited). Zero whenever Awaiting is, and in every claim, since
	// a delivery is claimed only once no answer is awaited or its read-back found none (decide).
	Unanswered time.Time `json:"unanswered,omitzero"`
	// InFlight is a claim: a sweeper is asking GitHub for the delivery and has not recorded the
	// answer. The claim is the only write before the request, so a sweeper that dies before its
	// outcome write leaves the record as it was but for this, ClaimedAt and Delivery.
	InFlight bool `json:"in_flight,omitempty"`
	// ClaimedAt is when the claim was written, on the claiming sweeper's clock. The claim stands
	// until claimDeadline after it.
	ClaimedAt time.Time `json:"claimed_at,omitzero"`
	// Pending is the index entry this record's last writer wrote (pendingFor), empty once the
	// record is closed and in a record an older build wrote, which had no index to write to. An
	// entry some other record names, or one no record names at all, is a stray a sweep that reads
	// it deletes, so this is what makes that repair exact.
	Pending string `json:"pending,omitempty"`
}

// claimDeadline is how long a claim stands: three times githubapp.RequestTimeout, the longest one
// redelivery request takes before its client gives up on it, so a live claimant has GitHub's answer
// and writes it well before another sweeper takes the delivery from it. A claim older than that is
// void: its sweeper died between the claim and the outcome write, and the delivery is decided
// again. One sweeper's clock writes ClaimedAt and another's reads it; a minute is far above the
// clock skew between nodes.
func claimDeadline() time.Duration { return 3 * githubapp.RequestTimeout }

func claimEndsAt(claimedAt time.Time) time.Time { return claimedAt.Add(claimDeadline()) }

func (r record) claimEndsAt() time.Time { return claimEndsAt(r.ClaimedAt) }

func (r record) closed() bool { return r.Delivered || r.Expired }

// decidedFrom reports whether a sweep has decided the delivery from its failed attempt attempt or a
// newer one, or settled it: every decision from a failed attempt writes that attempt to the record
// (decide), and a closed record is settled whatever attempt it missed. The bucket keeps a record
// longer than GitHub keeps an attempt, so a missing record, the zero record, is one no sweep
// decided from.
func (r record) decidedFrom(attempt int64) bool { return r.closed() || attempt <= r.Seen }

// open reports that the delivery is still the sweep's to act on: not closed, and naming the
// delivery a request would be made for. A record that names none is a claim undone before its
// request was sent, which the listing brings back itself.
func (r record) open() bool { return !r.closed() && r.Delivery.GUID != "" }

// awaitingSince is when the request lies whose answer no sweep has read, as of now: Awaiting; the
// later of that and the claim, for a claim that has run out, since its sweeper may have sent the
// request before it died; or for a record an older build wrote, which holds neither Awaiting nor
// Seen since that build read every answer from a listing of every status, the time of its last
// request, so a sweep reads that answer once too. A closed record awaits nothing, and nor does one
// a live claim holds: its sweeper writes the answer's due time itself.
func (r record) awaitingSince(now time.Time) time.Time {
	switch {
	case !r.open():
		return time.Time{}
	case r.InFlight:
		if now.Before(r.claimEndsAt()) {
			return time.Time{}
		}
		return later(r.Awaiting, r.ClaimedAt)
	case !r.Awaiting.IsZero():
		return r.Awaiting
	case r.Seen == 0 && r.Attempts+r.Refusals > 0:
		return r.LastAttemptAt
	}
	return time.Time{}
}

// unanswered reports that a read found no answer to the request the record awaits the answer to
// (Unanswered), before its next request was due.
func (r record) unanswered() bool { return !r.Unanswered.IsZero() }

type cursorRecord struct {
	At time.Time `json:"at"`
	// Indexed is this build's mark on the cursor: every sweep that writes one sets it, and a
	// build without the index writes a cursor carrying no such field. So a cursor read without
	// it says a build that writes no index entry has swept since this build last did, and the
	// records that build created have none -- which is what makes the back-fill run again
	// whatever its marker says (backfillIndex). A bucket with no cursor at all has never been
	// swept, and its records are this build's own.
	Indexed bool `json:"indexed"`
	// Judged is the newest attempt GitHub listed to the sweeps up to the one that wrote the cursor,
	// by GitHub's own id and time; those sweeps judged it and every attempt below it down to where
	// their listings ended. The next running sweep lists back to it less listingLookback. A cursor
	// without it, which a build before this one wrote or a sweep wrote before GitHub listed it any
	// attempt, sends the next sweep back to At less cursorOverlap.
	Judged *judgedAttempt `json:"judged,omitempty"`
	// Measured is this build's mark that every record a sweep decided since it wrote the cursor
	// holds Seen, so the next sweep can measure GitHub's lateness (lateness). A cursor without it,
	// which an older build wrote, measures nothing on the sweep that reads it.
	Measured bool `json:"measured,omitempty"`
	// WidenedUntil is until when every running sweep lists its newest attempts back to its cursor
	// less cursorOverlap rather than to listingLookback below the judged attempt, since a sweep
	// found GitHub logging a failed attempt later than widenAt (widenFor).
	WidenedUntil time.Time `json:"widened_until,omitzero"`
}

// judgedAttempt is the newest attempt GitHub has listed to the running sweeps, by the id and
// delivered_at GitHub gave it: the first of a head's first page when the head reads it, or else
// the one its cursor named (sweepRun.judged).
type judgedAttempt struct {
	ID          int64     `json:"id"`
	DeliveredAt time.Time `json:"delivered_at"`
}

// key is the key under which this sweeper keeps the state named base: base itself for the App
// hook, whose state the bucket's unprefixed keys hold -- whichever App's sweep ran with no hook
// before, whatever App the client signs as now -- and the hook, a dot and base for any other. So
// each hook has its own cursor, listing progress, back-fill marker, records and index
// entries in the one bucket. Records and entries have to be apart, not only told apart: GitHub
// gives an event one GUID on every webhook it reaches, so two hooks' deliveries of one event would
// otherwise share one record, and one hook's sweep would decide, claim and close the other's.
func (s *Sweeper) key(base string) string {
	if s.Hook == "" {
		return base
	}
	return s.Hook + "." + base
}

// ValidHook refuses a hook name a sweeper cannot keep its state under (Sweeper.Hook): anything but
// one to 64 letters, digits, '-' and '_', which keeps every key it adds one token longer and no
// more, and any first token of the App hook's own keys, whose records a scan of `guid.*` would
// otherwise meet beside that hook's own state.
func ValidHook(name string) error {
	if len(name) == 0 || len(name) > 64 || strings.IndexFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) >= 0 {
		return fmt.Errorf("a webhook redelivery hook is 1 to 64 letters, digits, '-' and '_'; got %q", githubapp.ShownBody(name))
	}
	if slices.Contains(appHookTokens, name) {
		return fmt.Errorf("a webhook redelivery hook cannot be %q, a first token of the App hook's own keys (%s)", name, strings.Join(appHookTokens, ", "))
	}
	return nil
}

// appHookTokens are the first tokens of the App hook's keys, none of which a hook may be named.
// since is the key the App hook's sweeps given a window of their own kept their progress under,
// which a bucket may still hold; gate is the key Dispatch writes for the App hook (gateKey).
var appHookTokens = []string{strings.TrimSuffix(recordPrefix, "."), strings.TrimSuffix(pendingPrefix, "."), cursorKey, indexKey, progressKey, "since", holdKey, answersKey, gateKey}

// openRecord is a due delivery: its record and revision, and at, the minute of the index entry
// that named it (openDue), zero for one no entry named.
type openRecord struct {
	guid     string
	record   record
	revision uint64
	at       time.Time
}

// sortOpenRecords puts the newest delivery first, the order a listing returns them in.
func sortOpenRecords(open []openRecord) {
	slices.SortFunc(open, func(a, b openRecord) int {
		return b.record.Delivery.DeliveredAt.Compare(a.record.Delivery.DeliveredAt)
	})
}

// scanOpenRecords reads every record of this sweeper's hook and returns the deliveries, newest
// first, whose record is open (neither Delivered nor Expired); the sweep acts on those its listing
// did not decide (Sweep). A refused request adds no attempt to
// GitHub's log, and a failed attempt leaves the listing long before 72 hours have passed, so once a
// delivery's failed attempts are older than the listing, its record is all that brings it back:
// to be asked again when it is due, expired, or closed when the listing shows GitHub delivered it.
// A record in flight is a sweeper's claim, which made no request yet: it comes back too, as
// ClaimedElsewhere while the claim stands (claimDeadline) and asked for again after it. A record
// that names no delivery is a claim undone before its request was sent; no request was made, and
// the listing still brings that delivery back.
//
// The index's back-fill reads it (backfillIndex) and pays three days of records for it.
//
// This reads the records through kvwatch.ScanExistingKeys, which is whole only once it has handed
// over every listed record the bucket still holds, and fails otherwise. A scan its idle timer ended
// is an error here and not a bucket with nothing more in it, which would under-report the open
// deliveries and say nothing.
//
// It returns only once the scan's Stop, the delete of the consumer nats.go made for the scan's
// watch, has returned (kvwatch.ScanStops), so a process that closes its NATS client after a sweep
// loses no delete still in flight to that close. The scan's context never ends, so nats.go cannot
// unsubscribe the watch before it.
func (s *Sweeper) scanOpenRecords() ([]openRecord, error) {
	var open []openRecord
	var stops kvwatch.ScanStops
	prefix := s.key(recordPrefix)
	_, err := kvwatch.ScanExistingKeys(stops.Context(context.Background()), s.state, prefix+"*", "webhook redelivery records", kvwatch.ScanIdleTimeout, s.Logger, func(entry kvwatch.Entry) error {
		guid := strings.TrimPrefix(entry.Key, prefix)
		var current record
		if err := json.Unmarshal(entry.Value, &current); err != nil {
			return fmt.Errorf("decode the redelivery record of %s: %w", githubapp.ShownBody(guid), err)
		}
		if !current.open() {
			return nil
		}
		if current.Delivery.GUID != guid {
			return fmt.Errorf("the redelivery record of %s names delivery %q", githubapp.ShownBody(guid), githubapp.ShownBody(current.Delivery.GUID))
		}
		open = append(open, openRecord{guid: guid, record: current, revision: entry.Revision})
		return nil
	})
	stops.Wait()
	if err != nil {
		return nil, fmt.Errorf("list the redelivery records: %w", err)
	}
	sortOpenRecords(open)
	return open, nil
}

// readState reads key's JSON value and its revision; an absent key is the zero value at revision
// zero. what names the value in an error, and holds a GUID only as githubapp.ShownBody shows it.
func readState[T any](kv bus.KeyValue, key, what string) (T, uint64, error) {
	var value T
	entry, err := kv.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return value, 0, nil
	}
	if err != nil {
		return value, 0, fmt.Errorf("read the redelivery %s: %w", what, bucketErr(err))
	}
	if err := json.Unmarshal(entry.Value(), &value); err != nil {
		return value, 0, fmt.Errorf("decode the redelivery %s: %w", what, err)
	}
	return value, entry.Revision(), nil
}

// writeState writes value's JSON at key only over revision (absent when zero), so a lost race is
// a conflict (bus.IsCASConflict), and returns the new revision. The error is the bucket's own, so
// that its caller can ask bus.IsCASConflict of it; the caller shows it through bucketErr once it
// has.
func writeState(kv bus.KeyValue, key string, value any, revision uint64) (uint64, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	if revision == 0 {
		return kv.Create(key, data)
	}
	return kv.Update(key, data, revision)
}

// openState opens the state with Open, under ctx, the sweep's context, at the start of every
// sweep: the one place the bucket is opened. The process's NATS client replaces a connection it
// lost with a new one, and a bucket opened on the old one answers nothing again, so a sweep never
// reuses the one the sweep before opened. It costs one stream read a sweep. A sweep it fails for
// sweeps nothing.
func (s *Sweeper) openState(ctx context.Context) error {
	state, err := s.Open(ctx)
	if err != nil {
		return err
	}
	s.state = state
	return nil
}

// readCursor reads the cursor whole, since what wrote it matters as much as where it is
// (cursorRecord). A bucket with no cursor answers the zero value at revision zero.
func (s *Sweeper) readCursor() (cursorRecord, uint64, error) {
	return readState[cursorRecord](s.state, s.key(cursorKey), "cursor")
}

// writeCursor records the sweep's start, marked as this build's and as measuring (Measured), the
// newest attempt its listing judged, and until when the look-back stays widened (cursorRecord). A
// lost race means another sweeper wrote a cursor at the same moment; either value serves.
func (s *Sweeper) writeCursor(at time.Time, judged *judgedAttempt, widenedUntil time.Time, revision uint64) {
	written := cursorRecord{At: at, Indexed: true, Judged: judged, Measured: true, WidenedUntil: widenedUntil}
	if _, err := writeState(s.state, s.key(cursorKey), written, revision); err != nil && !bus.IsCASConflict(err) {
		s.Logger.Warn("webhook redelivery cursor not written", "error", bucketErr(err))
	}
}

func (s *Sweeper) readRecord(guid string) (record, uint64, error) {
	return readState[record](s.state, s.recordKey(guid), "record of "+githubapp.ShownBody(guid))
}

func (s *Sweeper) recordKey(guid string) string { return s.key(recordPrefix + guid) }

// putRecord writes next only if the record is still at revision (absent when zero), so two
// sweepers never both request one attempt, and returns the new revision. It is the record write on
// its own; every caller but undoClaim goes through writeRecord, which keeps the index with it.
//
// A write that loses its compare-and-set is written false and no error: another sweeper decided
// the delivery first, and what that sweeper wrote carries the delivery on. A write the bucket
// refused is that error, shown through bucketErr once it is known not to be a lost race, and
// carries nothing on at all: the record still holds what it held, so its caller is what keeps the
// delivery from being lost (writeRecord, undoClaim).
func (s *Sweeper) putRecord(guid string, next record, revision uint64) (uint64, bool, error) {
	written, err := writeState(s.state, s.recordKey(guid), next, revision)
	switch {
	case err == nil:
		return written, true, nil
	case bus.IsCASConflict(err):
		return 0, false, nil
	default:
		return 0, false, bucketErr(err)
	}
}

// bucketErr is err, an error the sweep's bucket answered, as the sweep's lines and errors show it
// (githubapp.ShownErr), and nil for nil: err itself where githubapp.ShownBody shows its text
// whole, and otherwise an error whose text is err's text as ShownBody shows it, with the size of
// err's text. A refusal of bus.KeyValue quotes the key it refused whole (bus/kv.go's check and
// invalidKey), and every key of a delivery holds the delivery's GUID, which is GitHub's text and
// may be as long as a key may be. The cut error's Unwrap is err, so errors.Is and errors.As reach
// every class it carries (nats.ErrKeyNotFound, bus.ErrRefused, the lost compare-and-swap
// bus.IsCASConflict matches, and the rest).
//
// Every error the package takes from a call on its bucket passes through here once the caller has
// classified it. A scan of the bucket (kvwatch) is not such a call: its errors name the pattern
// this package scans by, which holds no GUID, and carry whole the error the scan's own visit
// answered, which this package wrote and bounded itself (scanOpenRecords).
func bucketErr(err error) error {
	return githubapp.ShownErr(err)
}
