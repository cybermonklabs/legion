package mergestate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// Subscribers answers which pull requests have a session subscribed to their topics: an interest
// row, of a live session or one not yet reaped, whose pattern names the pull request's number and
// matches its merge-state topic (NamesPullRequest). A session subscribed to every pull request
// (notifications.github.> or pr.>) is a monitor, not a pull request's owner, and reading every open
// pull request for it would spend GitHub's budget on no owner, so it does not count.
type Subscribers interface {
	// Sessions lists the sessions subscribed to p's topics by its number, sorted.
	Sessions(p PullRequest) []string
	// Subscriptions lists every pull request a session's interest names by its number, with its
	// sessions.
	Subscriptions() ([]Subscription, error)
}

// Subscription is a pull request and the sessions subscribed to its topics by its number.
type Subscription struct {
	PullRequest
	Sessions []string
}

// Publisher publishes an envelope on the bus: the listener's publisher, the one user that may
// publish on the GitHub lane.
type Publisher interface {
	Publish(contracts.Envelope) error
}

// Listener is the webhook listener's half: it owes reads on the deliveries of a pull request with a
// subscriber and on finding a subscriber with no record, and publishes the events Dispatch's reader
// decided.
type Listener struct {
	Bucket      Bucket
	Subscribers Subscribers
	Publisher   Publisher
	Log         *slog.Logger
	Now         func() time.Time
	scanned     map[PullRequest]bool
	// retired is each merged pull request whose record the scan deleted while a session still
	// subscribes to it: the scan gives it no record again, and a delivery of it owes no read
	// (retiredNow). The scan writes it and the webhook path reads it, under retiredMu.
	retired   map[PullRequest]bool
	retiredMu sync.Mutex
}

// PublishInterval is how often the listener looks for decided events, and ScanInterval how often
// it looks for a subscriber with no record.
const (
	PublishInterval = 5 * time.Second
	ScanInterval    = 30 * time.Second
)

// headActions are the pull_request actions that bring a head to read: a new pull request, one
// reopened, a push to its head, and one leaving draft. An edit owes a read only when it moves the
// base (changes.base).
var headActions = map[string]bool{"opened": true, "reopened": true, "synchronize": true, "ready_for_review": true}

type webhookTrigger struct {
	pull           PullRequest
	base           string
	closed, merged bool
}

func parseTrigger(event string, body map[string]any) (webhookTrigger, bool) {
	p := PullRequest{Owner: str(body, "repository", "owner", "login"), Repo: str(body, "repository", "name")}
	if p.Owner == "" || p.Repo == "" {
		return webhookTrigger{}, false
	}
	switch event {
	case "pull_request":
		action := str(body, "action")
		if !headActions[action] && action != "closed" && !(action == "edited" && nested(body, "changes", "base") != nil) {
			return webhookTrigger{}, false
		}
		if str(body, "pull_request", "state") != "open" && action != "closed" {
			return webhookTrigger{}, false
		}
		p.Number = contracts.GithubPRNumber(nested(body, "pull_request", "number"))
		if p.Number == "" {
			return webhookTrigger{}, false
		}
		merged, _ := nested(body, "pull_request", "merged").(bool)
		return webhookTrigger{pull: p, base: str(body, "pull_request", "base", "ref"), closed: action == "closed", merged: merged}, true
	case "push":
		branch, ok := strings.CutPrefix(str(body, "ref"), "refs/heads/")
		if ok && branch != "" {
			return webhookTrigger{pull: p, base: branch}, true
		}
	}
	return webhookTrigger{}, false
}

// Observe records a tracked delivery, by GitHub's delivery GUID, when the merge-state store is
// ready. GitHub sends a redelivery under the delivery's own GUID, and each delivery is applied to a
// record at most once, in this order of writes:
//
//  1. A receipt of the delivery (receiptKey) that has not outlived receiptLifetime says every record
//     the delivery reached has it: the repeat renews the receipt and writes no record.
//  2. Otherwise each record the delivery reaches takes it in one compare-and-swap write that holds
//     both its effect and its token (Record.InFlight; take). A record that holds the token already,
//     or whose read finds the receipt written meanwhile, owes nothing again.
//  3. Once every record took it, the listener writes the receipt, which the bucket removes
//     receiptLifetime after it is written (Bucket.PutExpiring).
//
// A crash before a record's write leaves that record to the repeat GitHub sends, and a crash after
// it leaves the token there, so a repeat owes that record nothing; a crash before the receipt costs
// the repeat only the record writes that renew the tokens. A record drops a token at its next
// delivery once the receipt exists (settle). The error of any write fails the delivery, so GitHub's
// redelivery finishes it. An empty GUID names no delivery: it is applied every time, and leaves no
// token and no receipt.
func (l *Listener) Observe(ctx context.Context, delivery, event string, body map[string]any) error {
	trigger, ok := parseTrigger(event, body)
	if !ok || l.Subscribers == nil {
		return nil
	}
	now := l.now()
	token := ""
	if delivery != "" {
		token = deliveryToken(delivery)
		if taken, err := l.received(token, now); err != nil || taken {
			if err != nil {
				return err
			}
			return l.receive(token, now)
		}
	}
	var reached bool
	var err error
	switch {
	case trigger.pull.Number == "":
		reached, err = l.basePushed(ctx, token, now, trigger.pull.Owner, trigger.pull.Repo, trigger.base)
	case trigger.closed:
		reached, err = l.closePushed(token, now, trigger.pull, trigger.base, trigger.merged)
	default:
		reached, err = l.headPushed(token, now, trigger.pull, trigger.base)
	}
	if err != nil || !reached || token == "" {
		return err
	}
	return l.receive(token, now)
}

// received reports whether the receipt of the delivery whose token is token says the delivery was
// applied: it exists and the listener took the delivery no more than receiptLifetime before now.
// The receipt is read from the stream's leader (Bucket.GetFromLeader), never from a copy a write
// behind: a record drops a token once a read finds its receipt, so a read that missed a receipt
// the bucket had acknowledged would find a record without the token and apply its delivery again.
func (l *Listener) received(token string, now time.Time) (bool, error) {
	value, _, err := l.Bucket.GetFromLeader(receiptKey(token))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the merge-state receipt %s: %w", receiptKey(token), err)
	}
	var receipt Receipt
	if err := json.Unmarshal(value, &receipt); err != nil {
		return false, fmt.Errorf("decode the merge-state receipt %s: %w", receiptKey(token), err)
	}
	return ms(now)-receipt.At <= receiptLifetime.Milliseconds(), nil
}

// receive writes the receipt of the delivery whose token is token, taken at now, to last
// receiptLifetime.
func (l *Listener) receive(token string, now time.Time) error {
	value, err := json.Marshal(Receipt{At: ms(now)})
	if err != nil {
		return err
	}
	if err := l.Bucket.PutExpiring(receiptKey(token), value, receiptLifetime); err != nil {
		return fmt.Errorf("write the merge-state receipt %s: %w", receiptKey(token), err)
	}
	return nil
}

// take has r take the delivery whose token is token at now, in the write that applies the
// delivery's effect, and reports whether r owes the effect. A record that holds the token owes
// nothing and renews the token's time, which the write keeps. A record whose receipt exists owes
// nothing and is not written (ErrUnchanged): the receipt is read after the record, so a record
// that lacks the token while the receipt is missing has never taken the delivery, since a token
// goes only once the receipt exists. An empty token is always owed and kept nowhere.
func (l *Listener) take(r *Record, token string, now time.Time) (bool, error) {
	if token == "" {
		return true, nil
	}
	if at, held := r.InFlight[token]; held {
		r.InFlight[token] = max(at, ms(now))
		return false, nil
	}
	if taken, err := l.received(token, now); err != nil || taken {
		if err != nil {
			return false, err
		}
		return false, ErrUnchanged
	}
	if err := l.settle(r, now); err != nil {
		return false, err
	}
	if r.InFlight == nil {
		r.InFlight = map[string]int64{}
	}
	r.InFlight[token] = ms(now)
	return true, nil
}

// settle drops each token of r whose delivery is done: its receipt exists, or the listener last
// took it more than receiptLifetime before now, past which GitHub sends it no more.
func (l *Listener) settle(r *Record, now time.Time) error {
	for token, at := range r.InFlight {
		if ms(now)-at > receiptLifetime.Milliseconds() {
			delete(r.InFlight, token)
			continue
		}
		taken, err := l.received(token, now)
		if err != nil {
			return err
		}
		if taken {
			delete(r.InFlight, token)
		}
	}
	return nil
}

// retiredNow reports whether p is a merged pull request whose record the scan retired (retired). A
// merged pull request takes no push, reopen or second close, so a delivery of it that comes after
// is a repeat GitHub sent again, whose token left with the record, and owes no read.
func (l *Listener) retiredNow(p PullRequest) bool {
	l.retiredMu.Lock()
	defer l.retiredMu.Unlock()
	return l.retired[p]
}

// headPushed retains a known trigger, and enables its read only while a session subscribes. It
// reports whether a record took the delivery (take).
func (l *Listener) headPushed(token string, now time.Time, p PullRequest, base string) (bool, error) {
	if l.retiredNow(p) {
		return false, nil
	}
	interested := len(l.Subscribers.Sessions(p)) > 0
	reached := false
	_, _, err := update(l.Bucket, p, interested, func(r *Record) error {
		reached = true
		if owed, err := l.take(r, token, now); err != nil || !owed {
			return err
		}
		r.Owe(base)
		until := now
		if interested {
			until = until.Add(3 * ScanInterval)
		}
		r.InterestUntil = ms(until)
		r.PullRequest = p
		r.ClosedAt, r.Merged = 0, false
		return nil
	})
	return reached, err
}

// closePushed blocks stale standing copies, without reading GitHub for an unsubscribed pull request.
func (l *Listener) closePushed(token string, now time.Time, p PullRequest, base string, merged bool) (bool, error) {
	if l.retiredNow(p) {
		return false, nil
	}
	interested := len(l.Subscribers.Sessions(p)) > 0
	reached := false
	_, _, err := update(l.Bucket, p, interested, func(r *Record) error {
		reached = true
		if owed, err := l.take(r, token, now); err != nil || !owed {
			return err
		}
		r.Owe(base)
		r.PullRequest = p
		r.Merged = r.Merged || merged
		if r.ClosedAt == 0 {
			r.ClosedAt = ms(now)
		}
		until := now
		if interested {
			until = until.Add(3 * ScanInterval)
		}
		r.InterestUntil = ms(until)
		return nil
	})
	return reached, err
}

// basePushed retains a trigger for each known, open pull request on this base. Without a
// subscriber the interest lease expires immediately: its next session must refresh before copying.
func (l *Listener) basePushed(ctx context.Context, token string, now time.Time, owner, repo, branch string) (bool, error) {
	recs, err := records(ctx, l.Bucket, RepositoryKeys(owner, repo), l.log())
	if err != nil {
		return false, err
	}
	reached := false
	var errs []error
	for _, r := range recs {
		if r.Closed || (r.Base != "" && r.Base != branch) {
			continue
		}
		interested := len(l.Subscribers.Sessions(r.PullRequest)) > 0
		if _, _, err := update(l.Bucket, r.PullRequest, false, func(r *Record) error {
			reached = true
			if owed, err := l.take(r, token, now); err != nil || !owed {
				return err
			}
			r.Owe("")
			until := now
			if interested {
				until = until.Add(3 * ScanInterval)
			}
			r.InterestUntil = ms(until)
			return nil
		}); err != nil {
			errs = append(errs, err)
		}
	}
	return reached, errors.Join(errs...)
}

// RefreshSubscribed owes a fresh read of each retained canonical record with a subscriber. Startup calls it
// before publishing, because webhooks may have arrived while the merge-state store was unavailable.
func (l *Listener) RefreshSubscribed(ctx context.Context) error {
	recs, err := records(ctx, l.Bucket, AllKeys, l.log())
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range recs {
		if r.TopicOnly || r.MovedTo != nil || len(l.Subscribers.Sessions(r.PullRequest)) == 0 {
			continue
		}
		now := l.now()
		_, _, err := update(l.Bucket, r.PullRequest, false, func(current *Record) error {
			current.Owe("")
			current.InterestUntil = ms(now.Add(3 * ScanInterval))
			return nil
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Scan gives each pull request with a subscriber and no record a record that owes a read (a
// session that subscribed after its pull request's last delivery), and sends each subscribed
// session that a standing conflict's event never reached a copy of it (copyOne).
func (l *Listener) Scan() error {
	subscriptions, err := l.Subscribers.Subscriptions()
	if err != nil {
		return err
	}
	recs, err := records(context.Background(), l.Bucket, AllKeys, l.log())
	if err != nil {
		return err
	}
	recs, err = l.prepareMoves(context.Background(), recs)
	if err != nil {
		return err
	}
	byTopic := map[string][]PullRequest{}
	for _, r := range recs {
		if !r.TopicOnly && r.MovedTo == nil {
			byTopic[Topic(r.PullRequest)] = append(byTopic[Topic(r.PullRequest)], r.PullRequest)
		}
	}
	l.retiredMu.Lock()
	for p := range l.retired {
		if len(l.Subscribers.Sessions(p)) == 0 {
			delete(l.retired, p)
		} else {
			byTopic[Topic(p)] = append(byTopic[Topic(p)], p)
		}
	}
	l.retiredMu.Unlock()
	var errs []error
	for _, s := range subscriptions {
		targets := byTopic[Topic(s.PullRequest)]
		if s.TopicOnly {
			errs = append(errs, l.scanOne(s.PullRequest))
		} else {
			targets = []PullRequest{s.PullRequest}
		}
		for _, p := range targets {
			errs = append(errs, l.scanOne(p), l.copyOne(p, s.Sessions))
		}
	}
	errs = append(errs, l.pruneRecords(recs))
	return errors.Join(errs...)
}

func (l *Listener) pruneRecords(recs []Record) error {
	now := l.now()
	var errs []error
	for _, r := range recs {
		if r.prunable(now) {
			errs = append(errs, l.pruneOne(r.PullRequest, now))
		}
	}
	return errors.Join(errs...)
}

func (l *Listener) pruneOne(p PullRequest, now time.Time) error {
	key := Key(p)
	for range updateAttempts {
		value, revision, err := l.Bucket.Get(key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		r, err := decode(key, value)
		if err != nil || !r.prunable(now) {
			return err
		}
		if err := l.settle(&r, now); err != nil {
			return err
		}
		if !r.TopicOnly && !r.Merged {
			// A closed pull request can reopen. Retire transient read state, never its sent
			// identities nor the tokens of deliveries still in flight (Record.InFlight), which a
			// later close's redelivery meets; clearing ClosedAt makes this compaction idempotent.
			compact := Record{PullRequest: r.PullRequest, OwedSeq: r.OwedSeq, Closed: true,
				Told: r.Told, Delivered: r.Delivered, Queued: r.Queued, InFlight: r.InFlight}
			value, err = json.Marshal(compact)
			if err != nil {
				return err
			}
			_, err = l.Bucket.Update(key, value, revision)
			if bus.IsCASConflict(err) {
				continue
			}
			return err
		}
		if len(r.InFlight) != 0 {
			// A delivery the record took has no receipt yet: the record stays, so GitHub's
			// redelivery finds the token, and a later scan retires it.
			return nil
		}
		err = l.Bucket.Delete(key, revision)
		if bus.IsCASConflict(err) {
			continue
		}
		if errors.Is(err, nats.ErrKeyNotFound) {
			return nil
		}
		if err == nil && r.Merged {
			l.retiredMu.Lock()
			if l.retired == nil {
				l.retired = map[PullRequest]bool{}
			}
			l.retired[p] = true
			l.retiredMu.Unlock()
		}
		return err
	}
	return fmt.Errorf("retire merge-state record %s: %d writers moved it first", key, updateAttempts)
}

// copyOne sends each of sessions that p's standing conflict never reached (it subscribed after the
// event was published, or no session was subscribed then) a copy on its own topic, while no event
// waits to be published and no trigger waits on a read, and records that it reached it. The copy's
// dedupe key names the session and the head, so a copy sent again after a crash is stored once.
func (l *Listener) copyOne(p PullRequest, sessions []string) error {
	value, _, err := l.Bucket.Get(Key(p))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	r, err := decode(Key(p), value)
	if err != nil {
		return err
	}
	if sessions := r.CopyOwed(sessions); len(sessions) != 0 {
		r, err = l.queueCopies(r.PullRequest, *r.Standing, sessions)
		if err != nil {
			return err
		}
	}
	return l.publishQueued(r)
}

// scanOne gives p a record that owes a read, when it has none.
func (l *Listener) scanOne(p PullRequest) error {
	if l.retiredNow(p) {
		return nil
	}
	sessions := l.Subscribers.Sessions(p)
	if len(sessions) == 0 {
		return nil
	}
	if l.scanned == nil {
		l.scanned = map[PullRequest]bool{}
	}
	now := l.now()
	_, _, err := update(l.Bucket, p, true, func(r *Record) error {
		fresh := !l.scanned[p]
		for _, session := range sessions {
			if !slices.Contains(r.Observed, session) {
				fresh = true
				r.Observed = append(r.Observed, session)
			}
		}
		r.InterestUntil = ms(now.Add(3 * ScanInterval))
		if r.OwedSeq == 0 || (fresh && r.Standing == nil) {
			r.Owe("")
			r.Resolved = false
		}
		return nil
	})
	if err == nil {
		l.scanned[p] = true
	}
	return err
}

// PublishPending publishes each decided event no listener has published yet.
func (l *Listener) PublishPending(ctx context.Context) error {
	recs, err := records(ctx, l.Bucket, AllKeys, l.log())
	if err != nil {
		return err
	}
	recs, err = l.prepareMoves(ctx, recs)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range recs {
		if r.MovedTo != nil {
			continue
		}
		if r.Pending != nil {
			errs = append(errs, l.publishOne(r))
		} else if len(r.Queued) != 0 {
			errs = append(errs, l.publishQueued(r))
		}
	}
	return errors.Join(errs...)
}

// publishOne retains each target before sending its copy. A retry completes every retained
// target, even if it no longer subscribes, under the same (pull request, head, session) stream key.
func (l *Listener) publishOne(r Record) error {
	event := *r.Pending
	r, err := l.queueCopies(r.PullRequest, event, l.Subscribers.Sessions(r.PullRequest))
	if err != nil {
		return err
	}
	if err := l.publishQueued(r); err != nil {
		return err
	}
	_, _, err = update(l.Bucket, r.PullRequest, false, func(current *Record) error {
		if !current.Published(event.Head, nil) {
			return ErrUnchanged
		}
		return nil
	})
	return err
}

func (l *Listener) queueCopies(p PullRequest, event Event, sessions []string) (Record, error) {
	r, _, err := update(l.Bucket, p, false, func(current *Record) error {
		changed := false
		for _, session := range sessions {
			changed = current.queue(event, session) || changed
		}
		if !changed {
			return ErrUnchanged
		}
		return nil
	})
	return r, err
}

func (l *Listener) publishQueued(r Record) error {
	for _, delivery := range r.Queued {
		event, session := delivery.Event, delivery.Session
		if err := l.Publisher.Publish(Copy(r.PullRequest, event, session)); err != nil {
			return fmt.Errorf("copy the merge state of %s/%s#%s to %s: %w", r.Owner, r.Repo, r.Number, session, err)
		}
		if _, _, err := update(l.Bucket, r.PullRequest, false, func(current *Record) error {
			current.recordDelivery(event.Head, session)
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// Run publishes decided events every PublishInterval and scans for new subscribers every
// ScanInterval until ctx ends.
func (l *Listener) Run(ctx context.Context) {
	publish, scan := time.NewTicker(PublishInterval), time.NewTicker(ScanInterval)
	defer publish.Stop()
	defer scan.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-publish.C:
			if err := l.PublishPending(ctx); err != nil {
				l.log().Warn("merge state publish pass failed", slog.String("error", err.Error()))
			}
		case <-scan.C:
			if err := l.Scan(); err != nil {
				l.log().Warn("merge state subscriber scan failed", slog.String("error", err.Error()))
			}
		}
	}
}

func (l *Listener) log() *slog.Logger {
	if l.Log == nil {
		return slog.Default()
	}
	return l.Log
}

func (l *Listener) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// Topic is the merge-state topic of p, under pr.<n> so that a session subscribed to pr.<n>.>
// receives it.
func Topic(p PullRequest) string {
	return contracts.GithubSubject(p.Owner, p.Repo, "pr."+p.Number+"."+TopicKind)
}

// Copy is the event of a standing conflict as a direct message to one session, on its own topic
// (contracts.AgentSendEnvelope), under a key that names the session, the pull request and the head.
func Copy(p PullRequest, e Event, session string) contracts.Envelope {
	env := Envelope(p, e)
	if e.Identity != nil {
		p = *e.Identity
	}
	digest := sha256.Sum256([]byte(TopicKind + "." + p.Owner + "/" + p.Repo + ".pr." + p.Number + "." + e.Head))
	env.Topic = contracts.LegacyAgentSubject(session)
	env.DedupeKey = "github.merge_state." + hex.EncodeToString(digest[:16]) + "." + session
	env.SourceEventID = strings.TrimPrefix(env.DedupeKey, "github.")
	return env
}

// Payload is the event's payload: the pull request, its conflicting head and base, and GitHub's
// answer.
type Payload struct {
	Kind        string `json:"kind"`
	Repo        string `json:"repo"`
	Number      string `json:"number"`
	URL         string `json:"url"`
	HeadSHA     string `json:"head_sha"`
	BaseRef     string `json:"base_ref"`
	Mergeable   string `json:"mergeable"`
	ConfirmedAt int64  `json:"confirmed_at"`
}

// Envelope is the event of a confirmed conflict of e.Head with e.Base. Its dedupe key names the
// pull request and the head (contracts.DedupeKeyNamesTheUpstreamEvent), so the stream stores one
// copy of it however often a listener publishes it within its duplicate window.
func Envelope(p PullRequest, e Event) contracts.Envelope {
	source := TopicKind + "." + p.Owner + "/" + p.Repo + ".pr." + p.Number + "." + e.Head
	payload, _ := json.Marshal(Payload{
		Kind: TopicKind, Repo: p.Owner + "/" + p.Repo, Number: p.Number,
		URL:     "https://github.com/" + p.Owner + "/" + p.Repo + "/pull/" + p.Number,
		HeadSHA: e.Head, BaseRef: e.Base, Mergeable: Conflicting, ConfirmedAt: e.ConfirmedAt,
	})
	return contracts.Envelope{
		EventID:       id.New(),
		Source:        "github",
		SourceEventID: source,
		Topic:         Topic(p),
		DedupeKey:     "github." + source,
		IssuedAt:      e.ConfirmedAt,
		PayloadSummary: contracts.OneLineSummary(fmt.Sprintf("pull request %s/%s#%s conflicts with %s at %s: merge %s into it",
			p.Owner, p.Repo, p.Number, e.Base, short(e.Head), e.Base)),
		Payload: string(payload),
		TraceID: id.New(),
	}
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// NamesPullRequest reports the pull request a subscription pattern names by its number, whose
// merge-state topic the pattern matches: notifications.github.<owner>.<repo>.pr.<n> followed by >,
// * or merge_state. owner and repo are the pattern's segments, which a subject writes sanitized
// (contracts.SanitizeSubjectSegment).
func NamesPullRequest(pattern string) (PullRequest, bool) {
	tokens := strings.Split(pattern, ".")
	if len(tokens) != 7 || tokens[0] != "notifications" || tokens[1] != "github" || tokens[4] != "pr" {
		return PullRequest{}, false
	}
	switch tokens[6] {
	case ">", "*", TopicKind:
	default:
		return PullRequest{}, false
	}
	if !validNumber(tokens[5]) {
		return PullRequest{}, false
	}
	for _, t := range tokens[2:4] {
		if t == "" || t == "*" || t == ">" {
			return PullRequest{}, false
		}
	}
	return PullRequest{Owner: tokens[2], Repo: tokens[3], Number: tokens[5]}, true
}

func nested(body map[string]any, keys ...string) any {
	var v any = body
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func str(body map[string]any, keys ...string) string {
	s, _ := nested(body, keys...).(string)
	return s
}
