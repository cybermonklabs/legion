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
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Subscribers reads who follows pulls, or every pull request where it is given none.
type Subscribers interface {
	Read(ctx context.Context, pulls ...PullRequest) (Followers, error)
}

// Followers is what one Read of Subscribers found. Sessions reads the interest bucket anew at each call, and the
// lists in the log as the Read found them, for the pull requests that the Read was given. Whole is false where
// those lists could not be read, so a session that only the log knows is missing: a later scan then brings it the
// conflict that stands.
type Followers interface {
	Whole() bool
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

// FormPublisher stores a copy on a subject that its envelope's topic does not name (bus.Client).
type FormPublisher interface {
	PublishStoredAs(ctx context.Context, subject string, item contracts.Envelope, msgID string) error
}

// Listener records what each subscribed pull request's merge state owes and publishes one copy of
// each confirmed conflict to each subscribed session. With Forms, it stores each copy on the
// merge-state form for its session (native.MergeStateSubject). Without it, Publisher publishes the
// copy on the session's agent subject. With Client, the client that Bucket reads and writes on, Run
// makes a scan that a planned renewal of Client's login cut once more on the new connection, where
// that connection is back within the scan's interval (bus.OnceMoreAfterRenewal); the second scan
// keeps the scan's own bounds.
type Listener struct {
	Bucket      Bucket
	Subscribers Subscribers
	Publisher   Publisher
	Forms       FormPublisher
	Client      *bus.Client
	Log         *slog.Logger
	Now         func() time.Time
	scanned     sync.Map
	retired     map[PullRequest]bool
	pushes      atomic.Pointer[pushIndex]
	noted       notedPushes
}

const (
	PublishInterval = 5 * time.Second
	ScanInterval    = 30 * time.Second
)

const keysAtOnce = 64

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
		return l.notePush(ctx, trigger.pull.Owner, trigger.pull.Repo, trigger.base)
	}
	if trigger.closed {
		return l.closePushed(ctx, trigger.pull, trigger.base, trigger.merged)
	}
	return l.headPushed(ctx, trigger.pull, trigger.base)
}

func (l *Listener) headPushed(ctx context.Context, p PullRequest, base string) error {
	followers, err := l.Subscribers.Read(ctx, p)
	if err != nil {
		return err
	}
	_, _, err = update(l.Bucket, p, len(followers.Sessions(p)) > 0, func(r *Record) error {
		r.Owe(base)
		r.InterestUntil = l.leaseEnd(followers, p)
		r.PullRequest = p
		r.ClosedAt, r.Merged = 0, false
		return nil
	})
	return err
}

func (l *Listener) closePushed(ctx context.Context, p PullRequest, base string, merged bool) error {
	followers, err := l.Subscribers.Read(ctx, p)
	if err != nil {
		return err
	}
	_, _, err = update(l.Bucket, p, len(followers.Sessions(p)) > 0, func(r *Record) error {
		r.Owe(base)
		r.PullRequest = p
		r.Merged = r.Merged || merged
		if r.ClosedAt == 0 {
			r.ClosedAt = ms(l.now())
		}
		r.InterestUntil = l.leaseEnd(followers, p)
		return nil
	})
	return err
}

func (l *Listener) basePushed(ctx context.Context, owner, repo string, branches ...string) error {
	filter := RepositoryKeys(owner, repo)
	index := l.pushes.Load()
	var pulls []PullRequest
	for len(branches) > 0 {
		found, caughtUp := index.pulls(ctx, filter, branches[0])
		if !caughtUp || l.pushes.Load() != index {
			break
		}
		pulls = append(pulls, found...)
		branches = branches[1:]
	}
	if len(branches) > 0 {
		recs, err := records(ctx, l.Bucket, filter, l.log())
		if err != nil {
			return err
		}
		for _, r := range recs {
			if !r.Closed && (r.Base == "" || slices.Contains(branches, r.Base)) {
				pulls = append(pulls, r.PullRequest)
			}
		}
	}
	if len(pulls) == 0 {
		return nil
	}
	followers, err := l.Subscribers.Read(ctx, pulls...)
	if err != nil {
		return err
	}
	return l.oweEach(followers, pulls)
}

func (l *Listener) RefreshSubscribed(ctx context.Context) error {
	followers, err := l.Subscribers.Read(ctx)
	if err != nil {
		return err
	}
	recs, err := records(ctx, l.Bucket, AllKeys, l.log())
	if err != nil {
		return err
	}
	var pulls []PullRequest
	for _, r := range recs {
		if r.TopicOnly || r.MovedTo != nil {
			continue
		}
		if len(followers.Sessions(r.PullRequest)) > 0 || !followers.Whole() && !r.Closed {
			pulls = append(pulls, r.PullRequest)
		}
	}
	return l.oweEach(followers, pulls)
}

func (l *Listener) oweEach(followers Followers, pulls []PullRequest) error {
	return onEachKey(pulls, func(p PullRequest) error {
		var marked Record
		owe := func(r *Record) error {
			r.Owe("")
			r.InterestUntil = l.leaseEnd(followers, p)
			marked = *r
			return nil
		}
		_, owed, err := update(l.Bucket, p, false, owe)
		if err == nil && !owed || errors.Is(err, bus.ErrTooLarge) {
			_, _, err = update(leaderBucket{l.Bucket}, p, false, owe)
		}
		if errors.Is(err, bus.ErrTooLarge) {
			value, _ := encode(marked)
			l.log().Error("merge state cannot mark a pull request: its record is too large to store",
				slog.String("repository", p.Owner+"/"+p.Repo), slog.String("pull_request", p.Number), slog.String("branch", marked.Base),
				slog.Int("record_bytes", len(value)), slog.String("error", err.Error()))
			return nil
		}
		return err
	})
}

type leaderBucket struct{ Bucket }

func (b leaderBucket) Get(key string) ([]byte, uint64, error) { return b.GetFromLeader(key) }

func (l *Listener) leaseEnd(followers Followers, p PullRequest) int64 {
	until := l.now()
	if len(followers.Sessions(p)) > 0 {
		until = until.Add(3 * ScanInterval)
	}
	return ms(until)
}

func onEachKey(pulls []PullRequest, work func(PullRequest) error) error {
	named := map[string]bool{}
	pulls = slices.DeleteFunc(slices.Clone(pulls), func(p PullRequest) bool {
		key := Key(p)
		again := named[key]
		named[key] = true
		return again
	})
	errs := make([]error, len(pulls))
	var working errgroup.Group
	working.SetLimit(keysAtOnce)
	for i, p := range pulls {
		working.Go(func() error {
			errs[i] = work(p)
			return nil
		})
	}
	_ = working.Wait()
	return errors.Join(errs...)
}

func (l *Listener) Scan() error {
	followers, err := l.Subscribers.Read(context.Background())
	if err != nil {
		return err
	}
	subscriptions, err := followers.Subscriptions()
	if err != nil {
		return err
	}
	recs, notes, err := stored(context.Background(), l.Bucket, AllKeys, l.log())
	if err != nil {
		return err
	}
	return l.scanSubscribed(followers, subscriptions, recs, notes)
}

func (l *Listener) scanSubscribed(followers Followers, subscriptions []Subscription, recs []Record, notes []pushNote) error {
	recs, err := l.prepareMoves(context.Background(), func() (Followers, error) { return followers, nil }, recs)
	if err != nil {
		_, worked := l.workPushes(context.Background(), notes)
		return errors.Join(err, worked)
	}
	byTopic := map[string][]PullRequest{}
	known := func(p PullRequest) {
		topic := strings.ToLower(Topic(p))
		byTopic[topic] = append(byTopic[topic], p)
	}
	for _, r := range recs {
		if !r.TopicOnly && r.MovedTo == nil {
			known(r.PullRequest)
		}
	}
	for p := range l.retired {
		if len(followers.Sessions(p)) > 0 {
			known(p)
		} else if followers.Whole() {
			delete(l.retired, p)
		}
	}
	var pulls []PullRequest
	sessions := map[string][]string{}
	add := func(p PullRequest, of []string) {
		pulls = append(pulls, p)
		sessions[Key(p)] = slices.Concat(sessions[Key(p)], of)
	}
	for _, s := range subscriptions {
		add(s.PullRequest, s.Sessions)
		if s.TopicOnly {
			for _, p := range byTopic[strings.ToLower(Topic(s.PullRequest))] {
				if Topic(p) == Topic(s.PullRequest) {
					add(p, s.Sessions)
				} else {
					add(p, followers.Sessions(p))
				}
			}
		}
	}
	renewed := onEachKey(pulls, func(p PullRequest) error { return l.scanOne(followers, p) })
	// A push may have cleared a standing conflict, so its mark comes before the copies.
	_, worked := l.workPushes(context.Background(), notes)
	copied := onEachKey(pulls, func(p PullRequest) error {
		if p.TopicOnly {
			return nil
		}
		return l.copyOne(p, sessions[Key(p)])
	})
	if !followers.Whole() {
		recs = slices.DeleteFunc(recs, func(r Record) bool { return r.TopicOnly })
	}
	return errors.Join(renewed, worked, copied, l.pruneRecords(recs))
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
	read := l.Bucket.Get
	for range updateAttempts {
		value, revision, err := read(key)
		read = l.Bucket.GetFromLeader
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

func (l *Listener) scanOne(followers Followers, p PullRequest) error {
	if l.retired[p] {
		return nil
	}
	_, renewed, err := update(l.Bucket, p, true, func(r *Record) error {
		sessions := followers.Sessions(p)
		if len(sessions) == 0 {
			return ErrUnchanged
		}
		_, scanned := l.scanned.Load(p)
		fresh := !scanned
		for _, session := range sessions {
			if !slices.Contains(r.Observed, session) {
				fresh = true
				r.Observed = append(r.Observed, session)
			}
		}
		if !fresh && r.OwedSeq != 0 && r.InterestUntil > ms(l.now().Add(2*ScanInterval)) {
			return ErrUnchanged
		}
		r.InterestUntil = ms(l.now().Add(3 * ScanInterval))
		if r.OwedSeq == 0 || (fresh && r.Standing == nil) {
			if p.TopicOnly && r.OwedSeq == 0 {
				r.Incarnation = id.New()
			}
			r.Owe("")
			r.Resolved = false
			if p.TopicOnly {
				r.NextReadAt = 0
			}
		}
		return nil
	})
	if renewed {
		l.scanned.Store(p, true)
	}
	return err
}

func (l *Listener) PublishPending(ctx context.Context) error {
	recs, err := records(ctx, l.Bucket, AllKeys, l.log())
	if err != nil {
		return err
	}
	followers := sync.OnceValues(func() (Followers, error) { return l.Subscribers.Read(ctx) })
	recs, err = l.prepareMoves(ctx, followers, recs)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range recs {
		if r.MovedTo != nil {
			continue
		}
		if r.Pending != nil {
			errs = append(errs, l.publishOne(followers, r))
		} else if len(r.Queued) != 0 {
			errs = append(errs, l.publishQueued(r))
		}
	}
	return errors.Join(errs...)
}

func (l *Listener) publishOne(followers func() (Followers, error), r Record) error {
	event := *r.Pending
	read, err := followers()
	if err != nil {
		return err
	}
	r, err = l.queueCopies(r.PullRequest, event, read.Sessions(r.PullRequest))
	if err != nil {
		return err
	}
	if err := l.publishQueued(r); err != nil {
		return err
	}
	_, _, err = update(l.Bucket, r.PullRequest, false, func(current *Record) error {
		if !current.Published(event.Head) {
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
		subject, unnamed := l.copySubject(r.PullRequest, session)
		if unnamed == nil {
			if err := l.publishCopy(subject, Copy(r.PullRequest, event, session)); err != nil {
				return fmt.Errorf("copy the merge state of %s/%s#%s to %s: %w", r.Owner, r.Repo, r.Number, session, err)
			}
		}
		removed := false
		_, changed, err := update(l.Bucket, r.PullRequest, false, func(current *Record) error {
			removed = current.queues(event.Head, session)
			if !removed && slices.Contains(current.Delivered[event.Head], session) {
				return ErrUnchanged
			}
			current.recordDelivery(event.Head, session)
			return nil
		})
		if err != nil {
			return err
		}
		if unnamed != nil && removed && changed {
			l.log().Error("merge state copy not stored: its session's merge-state form cannot name it",
				slog.String("pull_request", r.Owner+"/"+r.Repo+"#"+r.Number), slog.String("session_id", session),
				slog.String("head", event.Head), slog.String("error", unnamed.Error()))
		}
	}
	return nil
}

func (l *Listener) copySubject(p PullRequest, session string) (string, error) {
	if l.Forms == nil {
		return "", nil
	}
	return native.MergeStateSubject(p.Owner, p.Repo, p.Number, session)
}

func (l *Listener) publishCopy(subject string, item contracts.Envelope) error {
	if subject == "" {
		return l.Publisher.Publish(item)
	}
	ctx, cancel := context.WithTimeout(context.Background(), bus.PublishBound)
	defer cancel()
	return l.Forms.PublishStoredAs(ctx, subject, item, bus.StoredMsgID(item))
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
			if err := l.scanAcrossRenewal(ctx); err != nil {
				l.log().Warn("merge state subscriber scan failed", slog.String("error", err.Error()))
			}
		}
	}
}

func (l *Listener) scanAcrossRenewal(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, ScanInterval)
	defer cancel()
	_, err := bus.OnceMoreAfterRenewal(ctx, l.Client, func() (struct{}, error) { return struct{}{}, l.Scan() })
	return err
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
		if !native.ValidSubjectToken(t) {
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
