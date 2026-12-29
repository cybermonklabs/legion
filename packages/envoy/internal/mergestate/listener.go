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
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

type Subscribers interface {
	Sessions(p PullRequest) []string
	Subscriptions() ([]Subscription, error)
}

type Subscription struct {
	PullRequest
	Sessions []string
}

type Publisher interface {
	Publish(contracts.Envelope) error
}

type Listener struct {
	Bucket      Bucket
	Subscribers Subscribers
	Publisher   Publisher
	Log         *slog.Logger
	Now         func() time.Time
	// uncovered holds each record of the first bucket listing of this listener's start refresh
	// that no refresh or scan of this listener has yet owed a read or found owed one since, with
	// its owed sequence at that listing.
	uncovered map[PullRequest]uint64
	retired   map[PullRequest]bool
	// seen holds each record of the start refresh's first listing and each record a scan of this
	// listener wrote: a scan that cannot make a missing topic record owes any other record of the
	// topic the read main's first scan of it owes (see scanRecord).
	seen map[PullRequest]bool
	// scanned is whether a scan of this listener has listed the bucket: a topic record that the
	// start's first scan makes owes fewer return reads (see returnsOwed).
	scanned bool
}

const (
	PublishInterval = 5 * time.Second
	ScanInterval    = 30 * time.Second
)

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

func (l *Listener) Observe(ctx context.Context, event string, body map[string]any) error {
	trigger, ok := parseTrigger(event, body)
	if !ok || l.Subscribers == nil {
		return nil
	}
	if trigger.pull.Number == "" {
		return l.basePushed(ctx, trigger.pull.Owner, trigger.pull.Repo, trigger.base)
	}
	if trigger.closed {
		return l.closePushed(trigger.pull, trigger.base, trigger.merged)
	}
	return l.headPushed(trigger.pull, trigger.base)
}

func (l *Listener) headPushed(p PullRequest, base string) error {
	interested := len(l.Subscribers.Sessions(p)) > 0
	now := l.now()
	_, _, err := update(l.Bucket, p, interested, func(r *Record) error {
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
	return err
}

func (l *Listener) closePushed(p PullRequest, base string, merged bool) error {
	interested := len(l.Subscribers.Sessions(p)) > 0
	now := l.now()
	_, _, err := update(l.Bucket, p, interested, func(r *Record) error {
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
	return err
}

func (l *Listener) basePushed(ctx context.Context, owner, repo, branch string) error {
	recs, err := records(ctx, l.Bucket, RepositoryKeys(owner, repo), l.log())
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range recs {
		if r.Closed || (r.Base != "" && r.Base != branch) {
			continue
		}
		interested := len(l.Subscribers.Sessions(r.PullRequest)) > 0
		now := l.now()
		if _, _, err := update(l.Bucket, r.PullRequest, false, func(r *Record) error {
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
	return errors.Join(errs...)
}

// RefreshSubscribed owes each subscribed record one read when the listener starts. Its first
// listing of the bucket fixes the sequence of each record, and the start owes each listed record a
// read at a new sequence once: here, or at the first scan that sees a session for it (see
// scanOne). A read owed at the listing does not cover the start, since the reader may have sent
// its query before the listener could record webhooks, and so read the pull request before a push
// that the listener acknowledged with no debt: the new sequence keeps that answer from settling
// the record. The cost is one more read of each record whose owed read settles between the listing
// and the write of its new sequence, that is whose query was in flight across the start. A record
// whose sequence moved since the listing, by a webhook, discovery or an earlier attempt of this
// refresh whose write was stored but its acknowledgment lost, was owed a read after the listener
// could record webhooks, so it owes none here. The refresh renews the lease of each subscribed
// canonical record it lists, so an owed record whose lease lapsed while the listener was down is
// read now. A topic record stays uncovered too, also one whose discovery was pending at the
// listing, since that discovery's catalog can predate the start: one repository's record cannot
// show that its topic names no other repository, so the first scan sends each topic to discovery
// once more. The start's read stands for the read main's first scan of each listed record owes, so
// each listed record is seen (see scanRecord).
func (l *Listener) RefreshSubscribed(ctx context.Context) error {
	recs, err := records(ctx, l.Bucket, AllKeys, l.log())
	if err != nil {
		return err
	}
	if l.uncovered == nil {
		l.uncovered = make(map[PullRequest]uint64, len(recs))
		for _, r := range recs {
			if r.MovedTo == nil {
				l.uncovered[r.PullRequest] = r.OwedSeq
				l.see(r.PullRequest)
			}
		}
	}
	var errs []error
	for _, r := range recs {
		if r.TopicOnly || r.MovedTo != nil || len(l.Subscribers.Sessions(r.PullRequest)) == 0 {
			continue
		}
		listed, uncovered := l.uncovered[r.PullRequest]
		now := l.now()
		_, _, err := update(l.Bucket, r.PullRequest, false, func(current *Record) error {
			if uncovered && current.OwedSeq == listed {
				current.Owe("")
			}
			current.InterestUntil = ms(now.Add(3 * ScanInterval))
			return nil
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		delete(l.uncovered, r.PullRequest)
	}
	return errors.Join(errs...)
}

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
	// A topic's records are those discovery matches to it (SameTopic): a session's topic may spell
	// the owner and name in another letter case than GitHub does.
	byTopic, listed := map[topicName][]PullRequest{}, map[string]Record{}
	for _, r := range recs {
		listed[Key(r.PullRequest)] = r
		if !r.TopicOnly && r.MovedTo == nil {
			byTopic[topicOf(r.PullRequest)] = append(byTopic[topicOf(r.PullRequest)], r.PullRequest)
		}
	}
	for p := range l.retired {
		if len(l.Subscribers.Sessions(p)) == 0 {
			delete(l.retired, p)
		} else {
			byTopic[topicOf(p)] = append(byTopic[topicOf(p)], p)
		}
	}
	first := !l.scanned
	l.scanned = true
	var errs []error
	for _, s := range subscriptions {
		if !s.TopicOnly {
			errs = append(errs, l.scanOne(s.PullRequest), l.copyOne(s.PullRequest, s.Sessions))
			continue
		}
		// The scan writes the topic record, which is what owes discovery, then each record of the
		// topic, as on main. A failed write of one holds back none of the others, so discovery can
		// still find a repository of the topic that has no record yet. Discovery changes neither
		// the sessions nor the lease of a record that exists, so it cannot hide from a scan that a
		// session joined or returned. A scan that makes the topic record, which was missing because
		// the topic's sessions left until a scan removed it, or because they never subscribed
		// before, puts in it each record of the topic that owes a return read (Returned, see
		// returnsOwed), where main's discovery of the new topic record owes each existing record a
		// read. A scan that writes such a record owes it the return once, marks the record with the
		// topic record's incarnation (ReturnsRead, one for each spelling of the topic), and then
		// drops it from the topic record (settleReturns). So a scan that could not write the record,
		// or whose lookup of its sessions found none, leaves the return owed to the next scans, and
		// a scan that could not drop it repeats no read, also when the topic record of another
		// spelling of the topic owed the record its return in the meantime. A scan that cannot make
		// a missing topic record owes no return read; it owes a record that neither the start's
		// listing held nor a scan of this listener wrote the read that main's first scan of that
		// record owes, so a session that came back to a record discovery made after the start is
		// read also while the bucket refuses the topic record.
		group := byTopic[topicOf(s.PullRequest)]
		topic, known, err := l.scanRecord(s.PullRequest, topicReturn{}, func(r *Record) {
			r.Returned = l.returnsOwed(group, listed, first)
		})
		errs = append(errs, err)
		if !known {
			topic, known = listed[Key(s.PullRequest)]
		}
		var done []string
		for _, p := range group {
			owed := topicReturn{topic: Key(s.PullRequest), unmade: !known}
			if known && slices.Contains(topic.Returned, Key(p)) {
				owed.incarnation = topic.Incarnation
			}
			_, written, err := l.scanRecord(p, owed, nil)
			if written && owed.incarnation != "" {
				done = append(done, Key(p))
			}
			errs = append(errs, err, l.copyOne(p, s.Sessions))
		}
		if known {
			errs = append(errs, l.settleReturns(s.PullRequest, topic, group, done))
		}
	}
	errs = append(errs, l.pruneRecords(recs))
	return errors.Join(errs...)
}

// returnsOwed lists the records of a topic's group that owe a return read when a scan makes the
// topic record: each record of the topic that the listener has not retired. A topic record that the
// start's first scan makes was already missing at the start, whose read came after that: the start's
// first scan puts in it only a record the start has not yet covered (see RefreshSubscribed), which
// then owes one read for both, and a record whose own lease is set and lapsed, as a session that
// left and came back since the start shows (listed holds the records of the scan's listing).
func (l *Listener) returnsOwed(group []PullRequest, listed map[string]Record, first bool) []string {
	now := ms(l.now())
	var keys []string
	for _, p := range group {
		if l.retired[p] {
			continue
		}
		if _, uncovered := l.uncovered[p]; first && !uncovered {
			if lease := listed[Key(p)].InterestUntil; lease == 0 || now < lease {
				continue
			}
		}
		keys = append(keys, Key(p))
	}
	return keys
}

// settleReturns drops from the record of topic the records whose return the scan wrote (done), and
// those no longer of the topic's group. It leaves a topic record that a scan made again since, whose
// incarnation differs, as it is.
func (l *Listener) settleReturns(topic PullRequest, held Record, group []PullRequest, done []string) error {
	settled := func(k string) bool {
		return slices.Contains(done, k) || !slices.ContainsFunc(group, func(p PullRequest) bool { return Key(p) == k })
	}
	if !slices.ContainsFunc(held.Returned, settled) {
		return nil
	}
	_, _, err := update(l.Bucket, topic, false, func(r *Record) error {
		if r.Incarnation != held.Incarnation || !slices.ContainsFunc(r.Returned, settled) {
			return ErrUnchanged
		}
		r.Returned = slices.DeleteFunc(r.Returned, settled)
		return nil
	})
	return err
}

// pruneRecords removes each listed record that is prunable. A topic record that the interest
// cache reports a session for stays, also when a failed write kept its scan from renewing it:
// only its absence shows a scan that its sessions left and came back.
func (l *Listener) pruneRecords(recs []Record) error {
	now := l.now()
	var errs []error
	for _, r := range recs {
		if r.prunable(now) && !(r.TopicOnly && len(l.Subscribers.Sessions(r.PullRequest)) > 0) {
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
		if !r.TopicOnly && !r.Merged {
			compact := Record{PullRequest: r.PullRequest, OwedSeq: r.OwedSeq, Closed: true,
				Told: r.Told, Delivered: r.Delivered, Queued: r.Queued}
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
		err = l.Bucket.Delete(key, revision)
		if bus.IsCASConflict(err) {
			continue
		}
		if errors.Is(err, nats.ErrKeyNotFound) {
			return nil
		}
		if err == nil && r.Merged {
			if l.retired == nil {
				l.retired = map[PullRequest]bool{}
			}
			l.retired[p] = true
		}
		return err
	}
	return fmt.Errorf("retire merge-state record %s: %d writers moved it first", key, updateAttempts)
}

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

// scanOne owes a read for a record that was never read and for a clean record that a session
// joins. It also owes one once for a record of the start listing that the refresh did not write,
// at a new sequence, also when it already owes a read (see RefreshSubscribed), a standing conflict
// included, since a push may have changed the pull request while the listener could record nothing.
// A topic record whose discovery is still pending at its start catch-up gets a new generation, so a
// discovery whose catalog predates the start cannot settle it. A record a scan first sees after the
// start listing, such as one that discovery made and owed, owes nothing for being new to this
// listener, unless the scan could not make the missing topic record of its topic (see Scan). A
// topic record that a scan makes, also one that it removed before, gets an incarnation of its own
// (see resolveTopic).
func (l *Listener) scanOne(p PullRequest) error {
	_, _, err := l.scanRecord(p, topicReturn{}, nil)
	return err
}

// topicReturn is what a scan of a record of a topic knows of the topic record of one spelling of
// that topic, whose key is topic (see Scan): the incarnation of the topic record when it holds the
// record as owing a return read, and whether the topic record is missing and the scan could not
// make it (unmade).
type topicReturn struct {
	topic, incarnation string
	unmade             bool
}

// scanRecord is scanOne. When owed names an incarnation, the topic record of that incarnation holds
// the record as owing a return read (see Scan): the scan owes the read if the record has not been
// owed the return of that incarnation of that topic record (ReturnsRead), is clean, owes no read
// and is not merged, as main's discovery of a new topic record owes an existing record one; a
// record that already owes a read keeps its sequence, so the answer of a query in flight still
// settles it. When the topic record is unmade, the scan owes a clean record that the start's
// listing did not hold and that no scan of this listener wrote (seen) a read, as main's first scan
// of a record does. It applies made, when not nil, to a record it makes. It reports the record it
// wrote, and whether it wrote the record or left it as retired, which a lookup that found no
// session for it does not.
func (l *Listener) scanRecord(p PullRequest, owed topicReturn, made func(*Record)) (Record, bool, error) {
	if l.retired[p] {
		return Record{}, true, nil
	}
	sessions := l.Subscribers.Sessions(p)
	if len(sessions) == 0 {
		return Record{}, false, nil
	}
	listed, uncovered := l.uncovered[p]
	unseen := owed.unmade && !l.seen[p]
	now := l.now()
	written, _, err := update(l.Bucket, p, true, func(r *Record) error {
		fresh := r.OwedSeq == 0
		if p.TopicOnly && fresh {
			r.Incarnation = id.New()
		}
		joined := false
		for _, session := range sessions {
			if !slices.Contains(r.Observed, session) {
				joined = true
				r.Observed = append(r.Observed, session)
			}
		}
		r.InterestUntil = ms(now.Add(3 * ScanInterval))
		returned := owed.incarnation != "" && r.ReturnsRead[owed.topic] != owed.incarnation
		if returned {
			if r.ReturnsRead == nil {
				r.ReturnsRead = map[string]string{}
			}
			r.ReturnsRead[owed.topic] = owed.incarnation
		}
		owe := fresh || ((joined || unseen) && r.Standing == nil) || (uncovered && r.OwedSeq == listed) ||
			(returned && r.Standing == nil && !r.Owed && !r.Merged)
		if owe {
			r.Owe("")
			r.Resolved = false
			if p.TopicOnly {
				r.NextReadAt = 0
			}
		}
		if fresh && made != nil {
			made(r)
		}
		return nil
	})
	if err == nil {
		if uncovered {
			delete(l.uncovered, p)
		}
		l.see(p)
	}
	return written, err == nil, err
}

func (l *Listener) see(p PullRequest) {
	if l.seen == nil {
		l.seen = map[PullRequest]bool{}
	}
	l.seen[p] = true
}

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

func Topic(p PullRequest) string {
	return contracts.GithubSubject(p.Owner, p.Repo, "pr."+p.Number+"."+TopicKind)
}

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
