// Package mergestate tells a session subscribed to a pull request's topics that the pull request's
// head conflicts with its base. GitHub sends no event when a push to the base makes a head
// conflict, and it starts no pull_request workflow on a conflicting head, so a session outside
// Legion would otherwise hear nothing of it.
//
// Three parts share one record per pull request in bus.MergeStateBucket:
//
//   - The webhook listener owes a read of a pull request with a subscriber when a push reaches its
//     head (a pull_request delivery) or its base (a push delivery) (Listener.Observe), and when it
//     finds a subscriber with no record (Listener.Scan).
//   - Dispatch's Reader, which holds the GitHub App's key, reads GitHub's `mergeable` for each
//     record whose read is due, five pull requests to a GraphQL query, and confirms a conflict with
//     two CONFLICTING reads of one head and base at least ConfirmWait apart. A confirmed head that
//     was never told gets one pending event (Record.Apply).
//   - The Listener sends the pending event separately to each subscribed session's existing inbox
//     and records each (head, session) identity. A later subscriber gets its own copy while the
//     confirmed conflict stands.
//
// tests/models/stall-notice-envoy states this protocol in Quint; mergestate's replay test holds
// this package to it.
package mergestate

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	// ConfirmWait is the least time between the two CONFLICTING reads that confirm a conflict, the
	// Legion daemon's conflictConfirmWait: GitHub's answer can change in the first seconds after a
	// push.
	ConfirmWait = time.Minute
	// LadderWait is how long a read waits after GitHub answered `unknown` (it computes `mergeable`
	// lazily, after a push to the head or the base), and after a read that failed.
	LadderWait = 30 * time.Second
	// ClaimWait is how long a reader's claim on a record holds another reader off: a reader that
	// stops mid-read leaves a claim that expires, and the read is due again.
	ClaimWait = 30 * time.Second
	// ClosedRetention bounds transient read state after an observed close, not sent identity.
	ClosedRetention = 60 * 24 * time.Hour
	// TopicKind is the topic kind of the event after pr.<n>, so a session subscribed to pr.<n>.>
	// receives it.
	TopicKind = "merge_state"
)

// GitHub's answers for `mergeable`, as its GraphQL API names them.
const (
	Mergeable   = "MERGEABLE"
	Conflicting = "CONFLICTING"
	Unknown     = "UNKNOWN"
)

// PullRequest names one pull request.
type PullRequest struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number string `json:"number"`
	// TopicOnly identifies a subscription name, never a canonical repository name.
	TopicOnly bool `json:"topic_only,omitempty"`
}

// FirstRead is a first CONFLICTING read of a head against a base, waiting for its second.
type FirstRead struct {
	Head string `json:"head"`
	Base string `json:"base"`
	At   int64  `json:"at"`
}

// Event is a confirmed conflict decided for publication.
type Event struct {
	Head        string `json:"head"`
	Base        string `json:"base"`
	ConfirmedAt int64  `json:"confirmed_at"`
	// Identity keeps a queued copy's original stream identity across a configured repository move.
	Identity *PullRequest `json:"identity,omitempty"`
}

// Claim is a reader's hold on a record while it reads GitHub: Seq is the record's OwedSeq when the
// read began, so an answer tells whether a trigger came after it.
type Claim struct {
	Until int64  `json:"until"`
	Seq   uint64 `json:"seq"`
}

// Delivery retains a target before its publish, so recovery completes its identity even if the
// session leaves before the publish acknowledgement can be recorded.
type Delivery struct {
	Event   Event  `json:"event"`
	Session string `json:"session"`
}

// Record is one pull request's merge state. Times are Unix milliseconds.
type Record struct {
	PullRequest
	// Base is the pull request's base branch, from its deliveries and each read; empty until either.
	Base string `json:"base,omitempty"`
	// Owed says a trigger owes a read; OwedSeq counts the triggers, so an answer read before the
	// last of them leaves the read owed.
	Owed    bool   `json:"owed,omitempty"`
	OwedSeq uint64 `json:"owed_seq,omitempty"`
	// Resolved marks a topic whose reads were durably owed for its observed sessions.
	Resolved bool `json:"resolved,omitempty"`
	// NextReadAt holds the next read back after an `unknown` answer or a failed read; Unknown counts
	// the `unknown` answers in a row.
	NextReadAt int64      `json:"next_read_at,omitempty"`
	Unknown    int        `json:"unknown,omitempty"`
	First      *FirstRead `json:"first,omitempty"`
	Told       []string   `json:"told,omitempty"`
	Pending    *Event     `json:"pending,omitempty"`
	// Standing is the last decided event while no read has found its head clean, closed or
	// replaced, and Reached the sessions its event was published or copied to: a session that
	// subscribes later gets a copy (Listener.copyOne).
	Standing *Event   `json:"standing,omitempty"`
	Reached  []string `json:"reached,omitempty"`
	// Delivered retains every sent (head, session), including across closes and reopens.
	Delivered map[string][]string `json:"delivered,omitempty"`
	Observed  []string            `json:"observed,omitempty"`
	Queued    []Delivery          `json:"queued,omitempty"`
	// MovedTo freezes the former record before its history and queue are copied. MoveCommitted
	// is set only after the destination owns them, so a restart can finish either write boundary.
	MovedTo       *PullRequest `json:"moved_to,omitempty"`
	MoveCommitted bool         `json:"move_committed,omitempty"`
	// InterestUntil is renewed by subscriber scans. Readers stop retrying after interest lapses.
	InterestUntil int64  `json:"interest_until,omitempty"`
	Claim         *Claim `json:"claim,omitempty"`
	// Closed says a read found the pull request closed or merged: nothing reads it until a
	// reopened delivery owes a read again.
	Closed   bool  `json:"closed,omitempty"`
	ClosedAt int64 `json:"closed_at,omitempty"`
	Merged   bool  `json:"merged,omitempty"`
	// InFlight holds, under the token of each delivery the listener applied to the record
	// (deliveryToken), when the listener last took it (Unix milliseconds), until that delivery's
	// receipt is written (Listener.Observe). The listener writes the token in the same write as the
	// delivery's effect, so a repeat that finds no receipt finds the token in each record the
	// delivery reached and owes it nothing again, whatever point a crash stopped the delivery at.
	// A token goes at the record's next delivery once its receipt exists or receiptLifetime has
	// passed (Listener.settle), so the record holds the deliveries still in flight and not the ones
	// done. Tokens outlive a read's reset of a closed record (Apply) and the compaction of one
	// (Listener.pruneOne).
	InFlight map[string]int64 `json:"in_flight,omitempty"`
}

// receiptLifetime is how long a delivery's receipt lasts after the listener last took the
// delivery. GitHub redelivers a delivery for three days after it delivered it
// (https://docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/redelivering-webhooks),
// and the hour past them covers a redelivery asked for at their end that GitHub sends late. A
// redelivery is a delivery GitHub can redeliver for three days too, so each one the listener takes
// renews its receipt; an attempt the listener never took renews nothing.
const receiptLifetime = 73 * time.Hour

// receiptPrefix begins the key of a delivery's receipt, receipt.<token>: two tokens, which no
// record's key (five, IsKey) has, so the records' filter (AllKeys) reads no receipt.
const receiptPrefix = "receipt."

// receiptKey is the bucket key of the receipt of the delivery whose token is token.
func receiptKey(token string) string { return receiptPrefix + token }

// Receipt says the listener applied a delivery to every record it reached (Listener.Observe). At
// is when the listener last took the delivery, Unix milliseconds: a receipt older than
// receiptLifetime says nothing, whether or not the bucket has removed it yet.
type Receipt struct {
	At int64 `json:"at"`
}

// deliveryTokenBytes bounds a delivery's token (deliveryToken).
const deliveryTokenBytes = 64

// deliveryToken is the token a delivery is kept under, in a record (Record.InFlight) and in its
// receipt's key: GitHub's GUID itself when it is at most deliveryTokenBytes of letters, digits and
// `-`, as GitHub's, 36-byte UUIDs, are; otherwise `_` and the base64url of its SHA-256, which no
// GUID kept as it is starts with. A token holds no `.`, so a receipt's key stays two tokens, and
// JSON writes it as it is. No signature covers X-GitHub-Delivery, so a signed body sent again
// under a forged header chooses the id. GitHub gives every webhook one GUID for one event (the
// `guid` of its delivery API: "shared with all deliveries for all webhooks that subscribe to this
// event"), so the deliveries of one event to both Apps' hooks share one token too.
func deliveryToken(delivery string) string {
	if len(delivery) <= deliveryTokenBytes && !strings.ContainsFunc(delivery, notTokenRune) {
		return delivery
	}
	sum := sha256.Sum256([]byte(delivery))
	return "_" + base64.RawURLEncoding.EncodeToString(sum[:])
}

func notTokenRune(c rune) bool {
	return !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-')
}

// Answer is GitHub's answer for one pull request.
type Answer struct {
	PullRequest
	// State is GitHub's OPEN, CLOSED or MERGED.
	State     string `json:"state"`
	Head      string `json:"head"`
	Base      string `json:"base"`
	Mergeable string `json:"mergeable"`
	// Seq is the record's OwedSeq when the read began (Claim.Seq).
	Seq uint64 `json:"seq"`
}

// keyCleaner writes one segment of a key: a dot, which splits a key, becomes `=`, as cistore's.
var keyCleaner = strings.NewReplacer(".", "=", "*", "_", ">", "_", " ", "_")

// KeyPrefix begins a canonical record's key: merge.<owner>.<repo>.pr<n>.state,
// which no CI record (four tokens) and no verify request (five, beginning verify) shares.
const KeyPrefix = "merge"

const topicKeyPrefix = "merge_topic"

const keySuffix = "state"

// Key is the bucket key of pull request p's record.
func Key(p PullRequest) string {
	if p.TopicOnly {
		return topicKeyPrefix + "." + contracts.SanitizeSubjectSegment(p.Owner) + "." + contracts.SanitizeSubjectSegment(p.Repo) + ".pr" + keyCleaner.Replace(p.Number) + "." + keySuffix
	}
	return KeyPrefix + "." + keyCleaner.Replace(p.Owner) + "." + keyCleaner.Replace(p.Repo) + ".pr" + keyCleaner.Replace(p.Number) + "." + keySuffix
}

// RepositoryKeys is the key filter of every record of one repository.
func RepositoryKeys(owner, repo string) string {
	return KeyPrefix + "." + keyCleaner.Replace(owner) + "." + keyCleaner.Replace(repo) + ".*." + keySuffix
}

// AllKeys is the key filter of every record: five tokens ending in state, as IsKey's. It is no
// wider, so a scan of the records reads no delivery's receipt (receiptKey), which the bucket holds
// beside them.
const AllKeys = "*.*.*.*." + keySuffix

// IsKey reports whether a key names a merge-state record in the dedicated bucket.
func IsKey(key string) bool {
	return (strings.HasPrefix(key, KeyPrefix+".") || strings.HasPrefix(key, topicKeyPrefix+".")) && strings.HasSuffix(key, "."+keySuffix) && strings.Count(key, ".") == 4
}

func ms(t time.Time) int64 { return t.UnixMilli() }

// Due reports whether a reader reads the record now: a read is owed, or a first read has waited
// ConfirmWait, no `unknown` answer's wait runs, and no other reader holds it.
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

// Owe records a trigger: a read is owed, an answer read before it does not answer it, and base, when
// the delivery names one, is the pull request's base.
func (r *Record) Owe(base string) {
	r.Owed = true
	r.OwedSeq++
	r.Closed = false
	if base != "" {
		r.Base = base
	}
}

// Take claims the record for one read at now; the claim carries the sequence its answer is read
// under.
func (r *Record) Take(now time.Time) Claim {
	r.Claim = &Claim{Until: ms(now) + ClaimWait.Milliseconds(), Seq: r.OwedSeq}
	return *r.Claim
}

// Fail ends a read that GitHub did not answer: the claim goes, and the read waits LadderWait.
func (r *Record) Fail(now time.Time) {
	r.Claim = nil
	r.NextReadAt = ms(now) + LadderWait.Milliseconds()
}

// told reports whether an event was decided for head.
func (r Record) told(head string) bool { return slices.Contains(r.Told, head) }

// Apply writes GitHub's answer a, read under the claim it ends, to the record at now, and reports
// whether it decided an event.
func (r *Record) Apply(a Answer, now time.Time) bool {
	if r.MovedTo != nil {
		return false
	}
	t := ms(now)
	r.Claim = nil
	if a.Seq != r.OwedSeq {
		return false
	}
	// The standing conflict ends with a read that finds its head clean, closed or replaced.
	if r.Standing != nil && (a.State != "OPEN" || a.Mergeable == Mergeable || a.Head != r.Standing.Head) {
		r.Standing = nil
	}
	if a.State != "OPEN" {
		*r = Record{PullRequest: r.PullRequest, Told: r.Told, Delivered: r.Delivered,
			Observed: r.Observed, Queued: r.Queued, OwedSeq: r.OwedSeq, Closed: true, ClosedAt: r.ClosedAt,
			Merged: r.Merged || a.State == "MERGED", InFlight: r.InFlight}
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
		return r.InterestUntil > 0 && t >= r.InterestUntil
	}
	return (r.Merged || (r.ClosedAt > 0 && t-r.ClosedAt >= ClosedRetention.Milliseconds())) &&
		(r.Claim == nil || r.Claim.Until <= t)
}

// Published clears the pending event of head after each subscribed session's copy is published.
// Explicit sessions also record their sent identities.
func (r *Record) Published(head string, sessions []string) bool {
	if r.Pending == nil || r.Pending.Head != head {
		return false
	}
	// The standing event, when a read has not ended it, is of this head: a newer decision would
	// have replaced the pending event too.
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

// CopyOwed lists the sessions of sessions that the standing event has not reached, while the
// listener publishes no event and no trigger waits on a read.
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
