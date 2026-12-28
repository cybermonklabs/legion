package mergestate

import (
	"encoding/json"
	"errors"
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

// Claim is a reader's hold on a record while it calls GitHub for it: Seq is the OwedSeq the call
// answers and InstallSeq the InstallSeq it saw. A listener of an earlier release rewrites a claim
// without InstallSeq, so a reply finds its claim by Until and Seq alone.
type Claim struct {
	Until      int64  `json:"until"`
	Seq        uint64 `json:"seq"`
	InstallSeq uint64 `json:"install_seq,omitempty"`
}

type Delivery struct {
	Event   Event  `json:"event"`
	Session string `json:"session"`
}

// Record is the merge-state record of a pull request, or of a subscription topic (TopicOnly). The
// listener and every Dispatch process write it, each release with the fields it knows.
//
// InstallSeq counts the installation events that covered the record while its read was owed, the
// wakes that ended its wait, and the resolutions of a topic that wrote the record, since a token
// minted before a repository was added to an installation may not see it. TokenSeq is the highest
// InstallSeq for which a call for the record held a token minted after that event: while
// TokenSeq < InstallSeq the record's next call reads with a token minted after the event
// (FreshToken). Neither falls: an event sets InstallSeq one past both, and a reply raises TokenSeq
// only to the InstallSeq its claim saw, so a reply never spends a newer event.
//
// AwaitsEvent names the event a read waits for instead of the 30-second ladder:
// AwaitsInstallation after ErrNoInstalledRepository, AwaitsPullRequest after ErrNoPullRequest.
// Once the wait's retries are spent it sets NextReadAt waitBound on, and the paths that end the
// wait at once (an installation event, a webhook that owes the record a read, a new session, a
// listener's first scan) clear both. The bound is the backstop for a wake that is lost with no
// redelivery, as when GitHub's answers lag an installation event past its retries, and for a
// rollback: a release that knows no such field, or a listener that rewrites the record without
// it, follows the same NextReadAt, about once a day for each waiting record.
//
// InstallationRetries and PullRequestRetries are how many more ErrNoInstalledRepository and
// ErrNoPullRequest answers retry at LadderWait before the record waits: an installation event
// grants eventRetries of the first, a webhook that owes the record a read, a new session or a
// listener's first scan grant eventRetries of the second, and each path that ends a wait grants
// those of the answer the record waited on (wake). GitHub answers each delivery once, and
// it has answered App server-to-server tokens with false 404s during replication lag
// (https://www.githubstatus.com/incidents/dnslv7xdl4fj), so the read after one can still find no
// installation or no pull request.
//
// ResolveAs is, for a topic, the current owner and name of its repository that a rename or
// transfer event named while the topic still named the former ones: the topic resolves under it,
// and the listener's scan keeps the records it resolved to read for the topic's sessions.
type Record struct {
	PullRequest
	Base                string              `json:"base,omitempty"`
	Owed                bool                `json:"owed,omitempty"`
	OwedSeq             uint64              `json:"owed_seq,omitempty"`
	Resolved            bool                `json:"resolved,omitempty"`
	NextReadAt          int64               `json:"next_read_at,omitempty"`
	InstallSeq          uint64              `json:"install_seq,omitempty"`
	TokenSeq            uint64              `json:"token_seq,omitempty"`
	AwaitsEvent         string              `json:"awaits_event,omitempty"`
	InstallationRetries int                 `json:"installation_retries,omitempty"`
	PullRequestRetries  int                 `json:"pull_request_retries,omitempty"`
	Unknown             int                 `json:"unknown,omitempty"`
	First               *FirstRead          `json:"first,omitempty"`
	Told                []string            `json:"told,omitempty"`
	Pending             *Event              `json:"pending,omitempty"`
	Standing            *Event              `json:"standing,omitempty"`
	Reached             []string            `json:"reached,omitempty"`
	Delivered           map[string][]string `json:"delivered,omitempty"`
	Observed            []string            `json:"observed,omitempty"`
	Queued              []Delivery          `json:"queued,omitempty"`
	MovedTo             *PullRequest        `json:"moved_to,omitempty"`
	ResolveAs           *PullRequest        `json:"resolve_as,omitempty"`
	MoveCommitted       bool                `json:"move_committed,omitempty"`
	InterestUntil       int64               `json:"interest_until,omitempty"`
	Claim               *Claim              `json:"claim,omitempty"`
	Closed              bool                `json:"closed,omitempty"`
	ClosedAt            int64               `json:"closed_at,omitempty"`
	Merged              bool                `json:"merged,omitempty"`
}

// Answer is GitHub's answer for one pull request of a query. NotFound is GitHub's NOT_FOUND for the
// number (ErrNoPullRequest), and such an answer holds nothing else.
type Answer struct {
	PullRequest
	State     string `json:"state"`
	Head      string `json:"head"`
	Base      string `json:"base"`
	Mergeable string `json:"mergeable"`
	Seq       uint64 `json:"seq"`
	NotFound  bool   `json:"not_found,omitempty"`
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

func (r *Record) Owe(base string) {
	r.Owed = true
	r.OwedSeq++
	r.Closed = false
	if base != "" {
		r.Base = base
	}
	r.endWait()
}

func (r *Record) Take(now time.Time) Claim {
	r.Claim = &Claim{Until: ms(now) + ClaimWait.Milliseconds(), Seq: r.OwedSeq, InstallSeq: r.InstallSeq}
	return *r.Claim
}

// Fail ends the claim of a call GitHub did not answer. A claim taken before the record's last owe
// answered an older trigger, so it leaves the newer owe's schedule as it is.
func (r *Record) Fail(now time.Time, err error) {
	stale := r.Claim != nil && r.Claim.Seq != r.OwedSeq
	r.Claim = nil
	if !stale {
		r.retryAfter(now, err)
	}
}

func (r Record) holds(c Claim) bool {
	return r.Claim != nil && r.Claim.Until == c.Until && r.Claim.Seq == c.Seq
}

func (r Record) needsFreshToken() bool { return r.TokenSeq < r.InstallSeq }

func (r *Record) heldFreshToken(c Claim) { r.TokenSeq = max(r.TokenSeq, c.InstallSeq) }

// readPending is whether the record still owes a read an installation event can make readable: an
// owed read, a read in flight, or the confirmation of a first CONFLICTING read (First), which Due
// reads a minute after it with no owed read, and which an installation's refusal can park. A topic
// owes its resolution until it is resolved.
func (r Record) readPending() bool {
	if r.TopicOnly {
		return !r.Resolved
	}
	return r.Owed || r.Claim != nil || r.First != nil
}

// The events a record's read can wait for (Record.AwaitsEvent).
const (
	AwaitsInstallation = "installation"
	AwaitsPullRequest  = "pull_request"
)

const (
	waitBound    = 24 * time.Hour
	eventRetries = 4
)

func (r *Record) retryAfter(now time.Time, err error) {
	var retries *int
	switch {
	case errors.Is(err, ErrNoInstalledRepository):
		r.AwaitsEvent, retries = AwaitsInstallation, &r.InstallationRetries
	case errors.Is(err, ErrNoPullRequest):
		r.AwaitsEvent, retries = AwaitsPullRequest, &r.PullRequestRetries
	default:
		r.AwaitsEvent = ""
	}
	if retries != nil && *retries == 0 {
		r.NextReadAt = ms(now.Add(waitBound))
		return
	}
	if retries != nil {
		*retries--
	}
	r.NextReadAt = ms(now.Add(LadderWait))
}

func (r *Record) endWait() {
	if r.AwaitsEvent != "" {
		r.AwaitsEvent, r.NextReadAt = "", 0
	}
}

func (r Record) waits(now time.Time) bool {
	return r.AwaitsEvent != "" || r.NextReadAt > ms(now.Add(LadderWait))
}

// wake ends the record's wait, if it waits, for a path that ends a wait at once: a webhook that owes
// the record a read, a new session, a listener's first scan, a base push. The read after it gets the
// retries of the answer the record waited on (a deadline an earlier release stored names none, so it
// gets both), and reads with a token minted after the wake. Only a wait raises InstallSeq: a wake runs
// on every head push, and a mint on each would cost a busy installation hundreds of mints an hour.
// Every wake grants the pull request retries, since GitHub can answer a webhook's pull request
// NOT_FOUND for a while.
func (r *Record) wake(now time.Time) {
	if r.waits(now) {
		if r.AwaitsEvent != AwaitsPullRequest {
			r.InstallationRetries = eventRetries
		}
		r.InstallSeq = max(r.InstallSeq, r.TokenSeq) + 1
		r.AwaitsEvent, r.NextReadAt = "", 0
	}
	r.PullRequestRetries = eventRetries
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
	r.InstallationRetries, r.PullRequestRetries, r.AwaitsEvent = 0, 0, ""
	if r.Standing != nil && (a.State != "OPEN" || a.Mergeable == Mergeable || a.Head != r.Standing.Head) {
		r.Standing = nil
	}
	if a.State != "OPEN" {
		*r = Record{PullRequest: r.PullRequest, Told: r.Told, Delivered: r.Delivered,
			Observed: r.Observed, Queued: r.Queued, OwedSeq: r.OwedSeq, InstallSeq: r.InstallSeq, TokenSeq: r.TokenSeq,
			Closed: true, ClosedAt: r.ClosedAt, Merged: r.Merged || a.State == "MERGED"}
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
