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
	ConfirmWait = time.Minute
	LadderWait  = 30 * time.Second
	// SettleWait is the wait after a first UNKNOWN answer, while GitHub computes the merge state. It
	// doubles with each further one, up to LadderWait, for UnknownRereads reads.
	SettleWait = 4 * time.Second
	// UnknownRereads is how many reads follow an UNKNOWN answer for one head and base at the waits
	// of SettleWait: a new head, a push to the base or a new base starts a new count, since GitHub
	// computes the merge state again for each. After them a record that GitHub still answers
	// UNKNOWN for is read once every UnknownWait while a session's interest lasts, and once more on
	// another event of its pull request, a new subscriber or a start of the reader, at the time the
	// waits of SettleWait would have read it.
	UnknownRereads = 6
	UnknownWait    = 10 * time.Minute
	// FailedMost is how many reads of a pull request, or resolutions of a topic, that fail in a row
	// park its record. A parked record is tried once every FailedWait while a session's interest
	// lasts, and once more on an event of its pull request, a new subscriber, a start of the reader,
	// or the first answer after queries of its installation, or resolutions of topics, failed in a row.
	// A trigger that comes while a try is in flight keeps its own try. FailedWindow after the record
	// parks, a trigger tries it no sooner than FailedWait after its last try.
	FailedMost      = 6
	FailedWait      = time.Hour
	FailedWindow    = 24 * time.Hour
	ClaimWait       = 30 * time.Second
	ClosedRetention = 60 * 24 * time.Hour
	TopicKind       = "merge_state"

	// UnresolvedWait is how long a topic that resolves to no installed repository waits before its
	// next resolution, and a pull request of a repository without the App before its next read. Only
	// an installation of the App on the repository can change either answer.
	UnresolvedWait = 10 * time.Minute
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

func (d Delivery) names(head, session string) bool {
	return d.Event.Head == head && d.Session == session
}

type Record struct {
	PullRequest
	Base          string              `json:"base,omitempty"`
	Owed          bool                `json:"owed,omitempty"`
	OwedSeq       uint64              `json:"owed_seq,omitempty"`
	Resolved      bool                `json:"resolved,omitempty"`
	NextReadAt    int64               `json:"next_read_at,omitempty"`
	Unknown       int                 `json:"unknown,omitempty"`
	Unsettled     int                 `json:"unsettled,omitempty"`
	UnsettledHead string              `json:"unsettled_head,omitempty"`
	Failed        int                 `json:"failed,omitempty"`
	TriedAt       int64               `json:"tried_at,omitempty"`
	ParkedAt      int64               `json:"parked_at,omitempty"`
	WokenAt       int64               `json:"woken_at,omitempty"`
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
	Claim         *Claim              `json:"claim,omitempty"`
	Closed        bool                `json:"closed,omitempty"`
	ClosedAt      int64               `json:"closed_at,omitempty"`
	Merged        bool                `json:"merged,omitempty"`
	// Incarnation is set once, when a scan makes a topic record. Discovery marks a topic record
	// resolved, or makes it wait, only while it still holds the incarnation discovery listed: a
	// topic record removed and made again starts its OwedSeq at 1 again, so only this tells the new
	// one from the one whose catalog discovery read. A process that does not know the field drops it
	// when it writes the record; discovery then looks the topic up once more, and with no incarnation
	// on either side it compares OwedSeq alone, as before the field.
	Incarnation string `json:"incarnation,omitempty"`
}

// Answer is what GitHub answered for one pull request, or in Err why it answered nothing for this one
// alone.
type Answer struct {
	PullRequest
	State     string `json:"state"`
	Head      string `json:"head"`
	Base      string `json:"base"`
	Mergeable string `json:"mergeable"`
	Seq       uint64 `json:"seq"`
	Err       error  `json:"-"`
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

const pullKeys, topicKeys = KeyPrefix + ".>", topicKeyPrefix + ".>"

func IsKey(key string) bool {
	return (strings.HasPrefix(key, KeyPrefix+".") || strings.HasPrefix(key, topicKeyPrefix+".")) && strings.HasSuffix(key, "."+keySuffix) && strings.Count(key, ".") == 4
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func settleStep(answers int) time.Duration {
	if answers < 1 {
		return LadderWait
	}
	return min(SettleWait<<min(answers-1, 3), LadderWait)
}

func (r Record) unknownWait() time.Duration {
	if r.unsettled() {
		return UnknownWait
	}
	return settleStep(r.Unknown)
}

func (r Record) parked() bool { return r.Failed >= FailedMost }

func (r Record) unsettled() bool { return r.Unsettled > UnknownRereads }

func (r Record) waits() bool { return r.parked() || r.unsettled() }

func (r *Record) wake(now time.Time) {
	if r.waits() {
		r.WokenAt = ms(now)
	}
	r.rewake(now)
}

func (r *Record) rewake(now time.Time) {
	switch {
	case r.parked():
		after := LadderWait
		if r.pastWindow(now) {
			after = FailedWait
		}
		r.NextReadAt = min(r.NextReadAt, r.TriedAt+after.Milliseconds())
	case r.unsettled():
		r.NextReadAt = min(r.NextReadAt, r.settleReadAfter(now))
	}
}

func (r Record) pastWindow(now time.Time) bool {
	return r.ParkedAt != 0 && ms(now) >= r.ParkedAt+FailedWindow.Milliseconds()
}

func (r *Record) keepWake(began, now time.Time) {
	if r.WokenAt != 0 && r.WokenAt >= ms(began) {
		r.rewake(now)
	}
}

func (r Record) settleReadAfter(now time.Time) int64 {
	t, at := ms(now), r.TriedAt
	for n := r.Unknown; ; n++ {
		step := settleStep(n).Milliseconds()
		if step == LadderWait.Milliseconds() && t > at+step {
			return at + (t-at+step-1)/step*step
		}
		if at += step; at >= t {
			return at
		}
	}
}

func (r *Record) miss(now time.Time, seq uint64) {
	r.Failed++
	r.TriedAt = ms(now)
	if r.Failed == FailedMost || r.parked() && r.ParkedAt == 0 {
		r.ParkedAt = r.TriedAt
	}
	if r.parked() {
		r.NextReadAt = ms(now.Add(FailedWait))
		if r.OwedSeq != seq {
			r.rewake(now)
		}
	}
}

func (r Record) Due(now time.Time) bool {
	if r.Resolved || r.MovedTo != nil {
		return false
	}
	t := ms(now)
	if r.InterestUntil != 0 && t >= r.InterestUntil {
		return false
	}
	if r.Closed || t < r.NextReadAt || (r.Claim != nil && t < r.Claim.Until) {
		return false
	}
	return r.Owed || (r.First != nil && t >= r.First.At+ConfirmWait.Milliseconds())
}

func (r Record) dueAt(now time.Time) (time.Time, bool) {
	if r.Resolved || r.MovedTo != nil || r.Closed || !r.Owed && r.First == nil {
		return time.Time{}, false
	}
	at := max(ms(now), r.NextReadAt)
	if r.Claim != nil {
		at = max(at, r.Claim.Until)
	}
	if !r.Owed {
		at = max(at, r.First.At+ConfirmWait.Milliseconds())
	}
	if r.InterestUntil != 0 && at >= r.InterestUntil {
		return time.Time{}, false
	}
	if at == ms(now) {
		return now, true
	}
	return time.UnixMilli(at), true
}

func (r *Record) Owe(base string) {
	r.Owed = true
	r.OwedSeq++
	r.Unknown = 0
	r.Closed = false
	if base != "" {
		r.Base = base
	}
}

func (r *Record) oweAt(base string, now time.Time) {
	r.wake(now)
	if base != "" && base != r.Base {
		r.Unsettled = 0
	}
	r.Owe(base)
}

func (r *Record) owePushedBase(now time.Time) {
	r.oweAt("", now)
	r.Unsettled = 0
}

func (r *Record) Take(now time.Time) Claim {
	r.Claim = &Claim{Until: ms(now) + ClaimWait.Milliseconds(), Seq: r.OwedSeq}
	return *r.Claim
}

// Fail ends the claim of a read that gave this record no answer, and the next one waits.
func (r *Record) Fail(now time.Time, wait time.Duration) {
	r.Claim, r.Unknown = nil, 0
	r.NextReadAt = ms(now.Add(wait))
}

func (r *Record) unresolved(now time.Time) {
	r.Fail(now, UnresolvedWait)
	r.Failed, r.ParkedAt = 0, 0
	r.Unsettled, r.UnsettledHead = 0, ""
}

// GiveBack ends a claim whose query told nothing of the record, which stays due.
func (r *Record) GiveBack() { r.Claim = nil }

func (r Record) told(head string) bool { return slices.Contains(r.Told, head) }

func (r *Record) Apply(a Answer, now time.Time) bool {
	if r.MovedTo != nil {
		return false
	}
	t := ms(now)
	r.Claim, r.Failed, r.ParkedAt = nil, 0, 0
	if a.Seq != r.OwedSeq {
		return false
	}
	if r.Standing != nil && (a.State != "OPEN" || a.Mergeable == Mergeable || a.Head != r.Standing.Head) {
		r.Standing = nil
	}
	if a.State != "OPEN" {
		*r = Record{PullRequest: r.PullRequest, Told: r.Told, Delivered: r.Delivered,
			Observed: r.Observed, Queued: r.Queued, OwedSeq: r.OwedSeq, Closed: true, ClosedAt: r.ClosedAt,
			Merged: r.Merged || a.State == "MERGED"}
		if r.ClosedAt == 0 {
			r.ClosedAt = t
		}
		return false
	}
	r.ClosedAt, r.Merged = 0, false
	rebased := a.Base != "" && r.Base != "" && a.Base != r.Base
	if a.Base != "" {
		r.Base = a.Base
	}
	if a.Mergeable != Mergeable && a.Mergeable != Conflicting {
		if a.Head != r.UnsettledHead || rebased {
			r.Unsettled, r.UnsettledHead = 0, a.Head
		}
		r.Unknown++
		r.Unsettled++
		r.TriedAt = t
		r.NextReadAt = ms(now.Add(r.unknownWait()))
		return false
	}
	r.Owed, r.NextReadAt, r.Unknown, r.TriedAt = false, 0, 0, 0
	r.Unsettled, r.UnsettledHead = 0, ""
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
		return r.InterestUntil > 0 && t >= r.InterestUntil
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
	if r.queues(e.Head, session) {
		return false
	}
	r.Queued = append(r.Queued, Delivery{Event: e, Session: session})
	return true
}

func (r *Record) queues(head, session string) bool {
	return slices.ContainsFunc(r.Queued, func(d Delivery) bool { return d.names(head, session) })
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
	r.Queued = slices.DeleteFunc(r.Queued, func(d Delivery) bool { return d.names(head, session) })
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
