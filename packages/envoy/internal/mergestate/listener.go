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
	scanned     map[PullRequest]bool
	retired     map[PullRequest]bool
	// legacySeq is each legacy record's owed count at this process's last scan (noteLegacy).
	legacySeq map[PullRequest]uint64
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
	p = l.canonical(p)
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
	p = l.canonical(p)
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
	repository := l.canonical(PullRequest{Owner: owner, Repo: repo})
	recs, err := records(ctx, l.Bucket, RepositoryKeys(repository.Owner, repository.Repo), l.log())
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

func (l *Listener) RefreshSubscribed(ctx context.Context) error {
	recs, err := records(ctx, l.Bucket, AllKeys, l.log())
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range recs {
		if r.TopicOnly || r.MovedTo != nil || l.legacy(r) || len(l.Subscribers.Sessions(r.PullRequest)) == 0 {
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
	errs := []error{l.noteLegacy(recs)}
	// GitHub matches owner and repository names without letter case, and a subscription topic, a
	// former name's alias target and the canonical record GitHub's listing names can each spell them
	// differently (resolver.go matches with strings.EqualFold), so the join folds case. A legacy
	// record joins nothing: it is read-only history (legacy.go).
	byTopic := map[string][]PullRequest{}
	listed := map[PullRequest]bool{}
	join := func(p PullRequest) {
		if !listed[p] {
			listed[p] = true
			byTopic[foldedTopic(p)] = append(byTopic[foldedTopic(p)], p)
		}
	}
	for _, r := range recs {
		if !r.TopicOnly && r.MovedTo == nil && !l.legacy(r) {
			join(r.PullRequest)
		}
	}
	for p := range l.retired {
		if len(l.Subscribers.Sessions(p)) == 0 {
			delete(l.retired, p)
		} else {
			join(p)
		}
	}
	// Subscriptions in two letter cases of one topic join one record: the scan writes it once, and
	// copies its standing conflict to the union of their sessions.
	subscribed := map[PullRequest][]string{}
	var targets []PullRequest
	for _, s := range subscriptions {
		joinedTo := byTopic[foldedTopic(s.PullRequest)]
		if s.TopicOnly {
			errs = append(errs, l.scanOne(s.PullRequest))
		} else {
			joinedTo = []PullRequest{s.PullRequest}
		}
		for _, p := range joinedTo {
			if _, seen := subscribed[p]; !seen {
				targets = append(targets, p)
			}
			subscribed[p] = append(subscribed[p], s.Sessions...)
		}
	}
	for _, p := range targets {
		sessions := subscribed[p]
		slices.Sort(sessions)
		errs = append(errs, l.scanOne(p), l.copyOne(p, slices.Compact(sessions)))
	}
	errs = append(errs, l.pruneRecords(recs))
	return errors.Join(errs...)
}

func (l *Listener) pruneRecords(recs []Record) error {
	now := l.now()
	var errs []error
	for _, r := range recs {
		if r.prunable(now) && !l.legacy(r) {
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

func (l *Listener) scanOne(p PullRequest) error {
	if l.retired[p] {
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
			if p.TopicOnly {
				r.NextReadAt = 0
			}
		}
		return nil
	})
	if err == nil {
		l.scanned[p] = true
	}
	return err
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
		if r.MovedTo != nil || l.legacy(r) {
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

// foldedTopic is Topic without letter case: the key on which a scan joins subscriptions and records.
func foldedTopic(p PullRequest) string { return strings.ToLower(Topic(p)) }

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
