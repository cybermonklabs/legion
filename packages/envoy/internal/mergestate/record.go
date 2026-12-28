package mergestate

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	ConfirmWait     = time.Minute
	LadderWait      = 30 * time.Second
	ClaimWait       = 30 * time.Second
	ClosedRetention = 60 * 24 * time.Hour
	TopicKind       = "merge_state"

	// UnresolvedWait is how long a topic that resolves to no installed repository waits before its
	// next resolution. Only an installation of the App on the repository can change that answer.
	UnresolvedWait = 10 * time.Minute
)

// A record's read interest. The listener's scan is its one writer (listener.go): Subscribed when the
// scan found a session for the pull request, Ended when it found none. A record no scan of this
// release has written has none, and keeps the lease of the release before it in InterestUntil.
const (
	Subscribed = "subscribed"
	Ended      = "ended"
)

const (
	Mergeable   = "MERGEABLE"
	Conflicting = "CONFLICTING"
	Unknown     = "UNKNOWN"
)

type PullRequest struct {
	Owner     string `json:"owner"`
	Repo      string `json:"repo"`
	Number    string `json:"number"`
	TopicOnly bool   `json:"topic_only,omitempty"`
}

type FirstRead struct {
	Head string `json:"head"`
	Base string `json:"base"`
	At   int64  `json:"at"`
}

type Event struct {
	Head        string       `json:"head"`
	Base        string       `json:"base"`
	ConfirmedAt int64        `json:"confirmed_at"`
	Identity    *PullRequest `json:"identity,omitempty"`
}

type Claim struct {
	Until int64  `json:"until"`
	Seq   uint64 `json:"seq"`
}

type Delivery struct {
	Event   Event  `json:"event"`
	Session string `json:"session"`
}

type Record struct {
	PullRequest
	Base          string              `json:"base,omitempty"`
	Owed          bool                `json:"owed,omitempty"`
	OwedSeq       uint64              `json:"owed_seq,omitempty"`
	Resolved      bool                `json:"resolved,omitempty"`
	NextReadAt    int64               `json:"next_read_at,omitempty"`
	Unknown       int                 `json:"unknown,omitempty"`
	First         *FirstRead          `json:"first,omitempty"`
	Told          []string            `json:"told,omitempty"`
	Pending       *Event              `json:"pending,omitempty"`
	Standing      *Event              `json:"standing,omitempty"`
	Reached       []string            `json:"reached,omitempty"`
	Delivered     map[string][]string `json:"delivered,omitempty"`
	Observed      []string            `json:"observed,omitempty"`
	Queued        []Delivery          `json:"queued,omitempty"`
	MovedTo       *PullRequest        `json:"moved_to,omitempty"`
	MoveCommitted bool                `json:"move_committed,omitempty"`
	InterestUntil int64               `json:"interest_until,omitempty"`
	Interest      string              `json:"interest,omitempty"`
	AwaitsScan    bool                `json:"awaits_scan,omitempty"`
	Claim         *Claim              `json:"claim,omitempty"`
	Closed        bool                `json:"closed,omitempty"`
	ClosedAt      int64               `json:"closed_at,omitempty"`
	Merged        bool                `json:"merged,omitempty"`
}

type Answer struct {
	PullRequest
	State     string `json:"state"`
	Head      string `json:"head"`
	Base      string `json:"base"`
	Mergeable string `json:"mergeable"`
	Seq       uint64 `json:"seq"`
}

var keyCleaner = strings.NewReplacer(".", "=", "*", "_", ">", "_", " ", "_")

const KeyPrefix = "merge"

const topicKeyPrefix = "merge_topic"

const keySuffix = "state"

func Key(p PullRequest) string {
	if p.TopicOnly {
		return topicKeyPrefix + "." + contracts.SanitizeSubjectSegment(p.Owner) + "." + contracts.SanitizeSubjectSegment(p.Repo) + ".pr" + keyCleaner.Replace(p.Number) + "." + keySuffix
	}
	return KeyPrefix + "." + keyCleaner.Replace(p.Owner) + "." + keyCleaner.Replace(p.Repo) + ".pr" + keyCleaner.Replace(p.Number) + "." + keySuffix
}

func RepositoryKeys(owner, repo string) string {
	return KeyPrefix + "." + keyCleaner.Replace(owner) + "." + keyCleaner.Replace(repo) + ".*." + keySuffix
}

const AllKeys = ">"

func IsKey(key string) bool {
	return (strings.HasPrefix(key, KeyPrefix+".") || strings.HasPrefix(key, topicKeyPrefix+".")) && strings.HasSuffix(key, "."+keySuffix) && strings.Count(key, ".") == 4
}

func ms(t time.Time) int64 { return t.UnixMilli() }

// Due reports whether a read of the record can start now. live is the reader's judgment of the
// listeners' heartbeat (heartbeat.go): whether a scan completed within StopAfter of now, on the
// reader's own clock.
func (r Record) Due(now time.Time, live bool) bool {
	if r.Resolved || r.MovedTo != nil || !r.readable(now, live) {
		return false
	}
	t := ms(now)
	if r.Closed || t < r.NextReadAt || (r.Claim != nil && t < r.Claim.Until) {
		return false
	}
	return r.Owed || (r.First != nil && t >= r.First.At+ConfirmWait.Milliseconds())
}

// readable is the record's read interest. A subscribed record is readable while the listeners scan
// and no webhook holds its read for the next scan; an ended one never is. A record no scan of this
// release has written keeps the previous release's lease: readable before InterestUntil, which
// that release always set past 1. InterestUntil 0 or 1 is the mirror this release writes for the
// previous release's reader (setInterest), and is not readable.
func (r Record) readable(now time.Time, live bool) bool {
	switch r.Interest {
	case Subscribed:
		return live && !r.AwaitsScan
	case "":
		return r.InterestUntil > 1 && ms(now) < r.InterestUntil
	}
	return false
}

// setInterest writes the read interest and the hold, and InterestUntil from them: the mirror the
// previous release's reader judges without a clock. It treats 0 as no limit and 1 (one millisecond
// after the epoch) as past on any clock, so it reads a record exactly while it is subscribed and
// not held. It reports whether the record changed.
func (r *Record) setInterest(interest string, awaitsScan bool) bool {
	until := int64(1)
	if interest == Subscribed && !awaitsScan {
		until = 0
	}
	changed := r.Interest != interest || r.AwaitsScan != awaitsScan || r.InterestUntil != until
	r.Interest, r.AwaitsScan, r.InterestUntil = interest, awaitsScan, until
	return changed
}

// webhookOwed is what a head, close or base webhook writes besides the read it owes. A webhook that
// found no session for the pull request holds that read until the next scan writes the record; one
// that found a session changes no interest. Neither grants a read: a record a webhook creates waits
// for the scan (unscanned).
func (r *Record) webhookOwed(interested bool) {
	if !interested {
		r.setInterest(r.Interest, true)
	}
	r.unscanned()
}

// unscanned gives a record that no scan has written, and that has no lease of the previous release,
// the mirror 1: neither release's reader reads it until a scan writes its interest. A webhook or a
// resolution that creates a record calls it.
func (r *Record) unscanned() {
	if r.Interest == "" && r.InterestUntil == 0 {
		r.InterestUntil = 1
	}
}

func (r *Record) Owe(base string) {
	r.Owed = true
	r.OwedSeq++
	r.Closed = false
	if base != "" {
		r.Base = base
	}
}

func (r *Record) Take(now time.Time) Claim {
	r.Claim = &Claim{Until: ms(now) + ClaimWait.Milliseconds(), Seq: r.OwedSeq}
	return *r.Claim
}

func (r *Record) Fail(now time.Time) {
	r.Claim = nil
	r.NextReadAt = ms(now) + LadderWait.Milliseconds()
}

func (r Record) told(head string) bool { return slices.Contains(r.Told, head) }

func (r *Record) Apply(a Answer, now time.Time) bool {
	if r.MovedTo != nil {
		return false
	}
	t := ms(now)
	r.Claim = nil
	if a.Seq != r.OwedSeq {
		return false
	}
	if r.Standing != nil && (a.State != "OPEN" || a.Mergeable == Mergeable || a.Head != r.Standing.Head) {
		r.Standing = nil
	}
	if a.State != "OPEN" {
		*r = Record{PullRequest: r.PullRequest, Told: r.Told, Delivered: r.Delivered,
			Observed: r.Observed, Queued: r.Queued, OwedSeq: r.OwedSeq, Closed: true, ClosedAt: r.ClosedAt,
			Merged: r.Merged || a.State == "MERGED", InterestUntil: r.InterestUntil, Interest: r.Interest, AwaitsScan: r.AwaitsScan}
		if r.ClosedAt == 0 {
			r.ClosedAt = t
		}
		return false
	}
	r.ClosedAt, r.Merged = 0, false
	if a.Base != "" {
		r.Base = a.Base
	}
	if a.Mergeable != Mergeable && a.Mergeable != Conflicting {
		r.Unknown++
		r.NextReadAt = t + LadderWait.Milliseconds()
		return false
	}
	r.Owed, r.NextReadAt, r.Unknown = false, 0, 0
	if a.Mergeable == Mergeable {
		r.First = nil
		return false
	}
	if r.Standing != nil && r.Standing.Head == a.Head && r.Standing.Base == a.Base {
		r.First = nil
		return false
	}
	if r.First != nil && r.First.Head == a.Head && r.First.Base == a.Base {
		if t < r.First.At+ConfirmWait.Milliseconds() {
			return false
		}
		r.First = nil
		event := &Event{Head: a.Head, Base: a.Base, ConfirmedAt: t}
		r.Standing, r.Reached = event, slices.Clone(r.Delivered[a.Head])
		if r.told(a.Head) {
			return false
		}
		r.Told = append(r.Told, a.Head)
		r.Pending = event
		return true
	}
	r.First = &FirstRead{Head: a.Head, Base: a.Base, At: t}
	return false
}

func (r Record) prunable(now time.Time) bool {
	if r.MovedTo != nil {
		return false
	}
	t := ms(now)
	if r.TopicOnly {
		// The scan deletes a topic record once it finds no session for it (Listener.endOne).
		return false
	}
	return (r.Merged || (r.ClosedAt > 0 && t-r.ClosedAt >= ClosedRetention.Milliseconds())) &&
		(r.Claim == nil || r.Claim.Until <= t)
}

func (r *Record) Published(head string, sessions []string) bool {
	if r.Pending == nil || r.Pending.Head != head {
		return false
	}
	r.Pending = nil
	for _, session := range sessions {
		r.recordDelivery(head, session)
	}
	return true
}

func (r *Record) queue(e Event, session string) bool {
	if r.MovedTo != nil || slices.Contains(r.Delivered[e.Head], session) {
		return false
	}
	for _, delivery := range r.Queued {
		if delivery.Event.Head == e.Head && delivery.Session == session {
			return false
		}
	}
	r.Queued = append(r.Queued, Delivery{Event: e, Session: session})
	return true
}

func (r *Record) recordDelivery(head, session string) {
	if r.Delivered == nil {
		r.Delivered = map[string][]string{}
	}
	if !slices.Contains(r.Delivered[head], session) {
		r.Delivered[head] = append(r.Delivered[head], session)
	}
	if r.Standing != nil && r.Standing.Head == head && !slices.Contains(r.Reached, session) {
		r.Reached = append(r.Reached, session)
	}
	r.Queued = slices.DeleteFunc(r.Queued, func(d Delivery) bool { return d.Event.Head == head && d.Session == session })
}

func (r Record) CopyOwed(sessions []string) []string {
	if r.MovedTo != nil || r.Standing == nil || r.Pending != nil || r.Owed || r.Closed {
		return nil
	}
	var out []string
	for _, s := range sessions {
		if !slices.Contains(r.Reached, s) {
			out = append(out, s)
		}
	}
	return out
}

func encode(r Record) ([]byte, error) { return json.Marshal(r) }

func decode(key string, value []byte) (Record, error) {
	var r Record
	if err := json.Unmarshal(value, &r); err != nil {
		return Record{}, fmt.Errorf("decode the merge-state record %s: %w", key, err)
	}
	if Key(r.PullRequest) != key {
		return Record{}, fmt.Errorf("the merge-state record at %s names %s/%s#%s", key, r.Owner, r.Repo, r.Number)
	}
	return r, nil
}
