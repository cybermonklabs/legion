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
	retiredMu   sync.Mutex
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

// receiptWorkLimit bounds how long one delivery waits for its optional receipt work (receiptTime):
// its reads and its write of the delivery's receipt, and the read of whether the bucket keeps
// receipts. A call it stops waiting for runs on (within).
const receiptWorkLimit = 2 * time.Second

// receiptReserve is the part of a delivery's remaining time that its optional receipt work leaves
// to what the delivery needs: the record of a pull request and the webhook's answer to GitHub. The
// receipt work of a base push runs only once its note is stored (observePush).
const receiptReserve = 5 * time.Second

// receiptTime bounds the optional receipt work of a delivery: receiptWorkLimit from now, and no
// later than receiptReserve before ctx's deadline. Main read and wrote no receipt, so a bucket
// that answers late must not turn a delivery main answered in time into a failed webhook.
func receiptTime(ctx context.Context) (context.Context, context.CancelFunc) {
	end := time.Now().Add(receiptWorkLimit)
	if deadline, ok := ctx.Deadline(); ok && deadline.Add(-receiptReserve).Before(end) {
		end = deadline.Add(-receiptReserve)
	}
	return context.WithDeadline(ctx, end)
}

// within runs work, a bucket call that takes no context, and answers ctx's error where ctx ends
// first. It does not cancel work, which runs on until the bucket answers it: a read from the
// stream's leader gives up after the bus's request timeout, but the wait to open the bucket and
// for its lock has no limit of its own (Bound.bucket). It starts no work once ctx has ended.
func within[T any](ctx context.Context, work func() (T, error)) (T, error) {
	var none T
	if ctx.Done() == nil {
		return work()
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	var value T
	var err error
	answered := make(chan struct{})
	go func() {
		value, err = work()
		close(answered)
	}()
	select {
	case <-answered:
		return value, err
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

func (l *Listener) Observe(ctx context.Context, delivery, event string, body map[string]any) error {
	trigger, ok := parseTrigger(event, body)
	if !ok || l.Subscribers == nil {
		return nil
	}
	now := l.now()
	if trigger.pull.Number == "" {
		return l.observePush(ctx, delivery, now, trigger)
	}
	receipts, stop := receiptTime(ctx)
	defer stop()
	token := ""
	if delivery != "" && l.keepsReceipts(receipts) {
		token = deliveryToken(delivery)
		if l.received(receipts, token, now) {
			l.receive(receipts, token, now)
			return nil
		}
	}
	var reached bool
	var err error
	if trigger.closed {
		reached, err = l.closePushed(receipts, token, now, trigger.pull, trigger.base, trigger.merged)
	} else {
		reached, err = l.headPushed(receipts, token, now, trigger.pull, trigger.base)
	}
	if err != nil || !reached || token == "" {
		return err
	}
	l.receive(receipts, token, now)
	return nil
}

// observePush notes a base push first, with the whole of ctx, as main's Observe noted it at once
// (main listener.go:115-116). No receipt work runs before the note, so a bucket that answers a
// receipt late cannot make a note that fits main's time miss the webhook's deadline. The receipt
// work then runs in what is left (receiptTime). The note is worked when WorkPushes takes it, which
// knows no delivery, so the receipt is what keeps a repeat of the delivery from noting the push
// again: a repeat whose receipt exists takes its note out again (unnotePush), puts back the notes
// it replaced, and renews the receipt.
func (l *Listener) observePush(ctx context.Context, delivery string, now time.Time, trigger webhookTrigger) error {
	note, replaced, err := l.notePush(ctx, trigger.pull.Owner, trigger.pull.Repo, trigger.base)
	if err != nil {
		return err
	}
	receipts, stop := receiptTime(ctx)
	defer stop()
	if delivery == "" || !l.keepsReceipts(receipts) {
		l.notedPush(note)
		return nil
	}
	token := deliveryToken(delivery)
	if !l.received(receipts, token, now) {
		l.notedPush(note)
	} else if err := l.unnotePush(receipts, note, replaced); err != nil {
		l.log().Warn("merge state may work the note of a repeated push: the note cannot be taken out",
			slog.String("key", note.key()), slog.String("error", err.Error()))
	}
	l.receive(receipts, token, now)
	return nil
}

// receiptKeeper is a Bucket that can say whether it keeps a receipt (KV.KeepsReceipts).
type receiptKeeper interface {
	KeepsReceipts() (bool, error)
}

// keepsReceipts reports whether Observe may dedupe a delivery by its receipt. A bucket whose stream
// refuses per-message TTLs refuses every receipt (PutExpiring), so each delivery would read a
// receipt that is never there and leave its token in flight on each record it reached until the
// token's lifetime passes. There, and where the answer cannot be read within ctx (receiptTime),
// Observe applies each delivery as a listener before receipts did: no receipt read or written, and
// no delivery held in flight on a record. A Bucket that cannot say keeps receipts.
func (l *Listener) keepsReceipts(ctx context.Context) bool {
	keeper, ok := l.Bucket.(receiptKeeper)
	if !ok {
		return true
	}
	keeps, err := within(ctx, keeper.KeepsReceipts)
	if err != nil {
		l.log().Warn("merge state applies the delivery without its receipt: the bucket's per-message TTLs cannot be read",
			slog.String("error", err.Error()))
		return false
	}
	return keeps
}

// received reports whether the receipt of the delivery whose token is token was taken within its
// lifetime. A receipt that cannot be read within ctx (receiptTime) says nothing, as no receipt
// does: the delivery is applied, as main applies every delivery, where failing it would answer
// GitHub 5xx and draw a redelivery main does not ask for. A record that still holds the token in
// flight (take) keeps the delivery from being applied twice there.
func (l *Listener) received(ctx context.Context, token string, now time.Time) bool {
	value, err := within(ctx, func() ([]byte, error) {
		value, _, err := l.Bucket.GetFromLeader(receiptKey(token))
		return value, err
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false
	}
	var receipt Receipt
	if err == nil {
		err = json.Unmarshal(value, &receipt)
	}
	if err != nil {
		l.log().Warn("merge state applies the delivery as if it had no receipt: the receipt cannot be read",
			slog.String("key", receiptKey(token)), slog.String("error", err.Error()))
		return false
	}
	return ms(now)-receipt.At <= receiptLifetime.Milliseconds()
}

// receive writes the receipt of an applied delivery. A receipt that cannot be written within ctx
// (receiptTime) leaves the delivery answered, as main answers a delivery whose records it wrote:
// each record it reached holds its token in flight until the token's lifetime passes (settle), so
// a repeat of it is not applied there again, and GitHub is asked for no redelivery.
func (l *Listener) receive(ctx context.Context, token string, now time.Time) {
	value, err := json.Marshal(Receipt{At: ms(now)})
	if err == nil {
		_, err = within(ctx, func() (struct{}, error) {
			return struct{}{}, l.Bucket.PutExpiring(receiptKey(token), value, receiptLifetime)
		})
	}
	if err != nil {
		l.log().Warn("merge state answers the delivery without its receipt: the receipt cannot be written",
			slog.String("key", receiptKey(token)), slog.String("error", err.Error()))
	}
}

func (l *Listener) take(ctx context.Context, r *Record, token string, now time.Time) (bool, error) {
	if token == "" {
		return true, nil
	}
	if at, held := r.InFlight[token]; held {
		r.InFlight[token] = max(at, ms(now))
		return false, nil
	}
	if l.received(ctx, token, now) {
		return false, ErrUnchanged
	}
	l.settle(ctx, r, now)
	if r.InFlight == nil {
		r.InFlight = map[string]int64{}
	}
	r.InFlight[token] = ms(now)
	return true, nil
}

// settle drops from r the tokens in flight whose lifetime has passed or whose receipt exists. A
// token whose receipt cannot be read within ctx stays (received).
func (l *Listener) settle(ctx context.Context, r *Record, now time.Time) {
	for token, at := range r.InFlight {
		if ms(now)-at > receiptLifetime.Milliseconds() || l.received(ctx, token, now) {
			delete(r.InFlight, token)
		}
	}
}

func (l *Listener) retiredNow(p PullRequest) bool {
	l.retiredMu.Lock()
	defer l.retiredMu.Unlock()
	return l.retired[p]
}

func (l *Listener) headPushed(ctx context.Context, token string, now time.Time, p PullRequest, base string) (bool, error) {
	if l.retiredNow(p) {
		return false, nil
	}
	reached := false
	_, _, err := update(l.Bucket, p, len(l.Subscribers.Sessions(p)) > 0, func(r *Record) error {
		reached = true
		if owed, err := l.take(ctx, r, token, now); err != nil || !owed {
			return err
		}
		r.Owe(base)
		r.InterestUntil = l.leaseEnd(p)
		r.PullRequest = p
		r.ClosedAt, r.Merged = 0, false
		return nil
	})
	return reached, err
}

func (l *Listener) closePushed(ctx context.Context, token string, now time.Time, p PullRequest, base string, merged bool) (bool, error) {
	if l.retiredNow(p) {
		return false, nil
	}
	reached := false
	_, _, err := update(l.Bucket, p, len(l.Subscribers.Sessions(p)) > 0, func(r *Record) error {
		reached = true
		if owed, err := l.take(ctx, r, token, now); err != nil || !owed {
			return err
		}
		r.Owe(base)
		r.PullRequest = p
		r.Merged = r.Merged || merged
		if r.ClosedAt == 0 {
			r.ClosedAt = ms(l.now())
		}
		r.InterestUntil = l.leaseEnd(p)
		return nil
	})
	return reached, err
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
	_, err := l.oweEach(pulls, "", l.now())
	return err
}

func (l *Listener) RefreshSubscribed(ctx context.Context) error {
	recs, err := records(ctx, l.Bucket, AllKeys, l.log())
	if err != nil {
		return err
	}
	var pulls []PullRequest
	for _, r := range recs {
		if !r.TopicOnly && r.MovedTo == nil && len(l.Subscribers.Sessions(r.PullRequest)) != 0 {
			pulls = append(pulls, r.PullRequest)
		}
	}
	_, err = l.oweEach(pulls, "", l.now())
	return err
}

// oweEach owes a read of each pull request's merge state. With a delivery's token, a record that
// the delivery already reached is not owed again (take); reached says whether any record's update
// ran.
func (l *Listener) oweEach(pulls []PullRequest, token string, now time.Time) (bool, error) {
	var reached atomic.Bool
	err := onEachKey(pulls, func(p PullRequest) error {
		var marked Record
		owe := func(r *Record) error {
			reached.Store(true)
			// oweEach's callers give no delivery's token (basePushed, RefreshSubscribed), so take
			// reads no receipt here; a webhook's deliveries are bounded in Observe (receiptTime).
			if owed, err := l.take(context.Background(), r, token, now); err != nil || !owed {
				return err
			}
			r.Owe("")
			r.InterestUntil = l.leaseEnd(p)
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
	return reached.Load(), err
}

type leaderBucket struct{ Bucket }

func (b leaderBucket) Get(key string) ([]byte, uint64, error) { return b.GetFromLeader(key) }

func (l *Listener) leaseEnd(p PullRequest) int64 {
	until := l.now()
	if len(l.Subscribers.Sessions(p)) > 0 {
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
	subscriptions, err := l.Subscribers.Subscriptions()
	if err != nil {
		return err
	}
	recs, notes, err := stored(context.Background(), l.Bucket, AllKeys, l.log())
	if err != nil {
		return err
	}
	return l.scanSubscribed(subscriptions, recs, notes)
}

func (l *Listener) scanSubscribed(subscriptions []Subscription, recs []Record, notes []pushNote) error {
	recs, err := l.prepareMoves(context.Background(), recs)
	if err != nil {
		_, worked := l.workPushes(context.Background(), notes)
		return errors.Join(err, worked)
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
	var pulls []PullRequest
	sessions := map[string][]string{}
	add := func(p PullRequest, of []string) {
		pulls = append(pulls, p)
		sessions[Key(p)] = slices.Concat(sessions[Key(p)], of)
	}
	for _, s := range subscriptions {
		add(s.PullRequest, s.Sessions)
		if s.TopicOnly {
			for _, p := range byTopic[Topic(s.PullRequest)] {
				add(p, s.Sessions)
			}
		}
	}
	renewed := onEachKey(pulls, l.scanOne)
	// A push may have cleared a standing conflict, so its mark comes before the copies.
	_, worked := l.workPushes(context.Background(), notes)
	copied := onEachKey(pulls, func(p PullRequest) error {
		if p.TopicOnly {
			return nil
		}
		return l.copyOne(p, sessions[Key(p)])
	})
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
		// A prune runs on the listener's own scan, not on a webhook's deadline, so its settle reads
		// each receipt as the prune reads the record: to the bus's own request timeout.
		l.settle(context.Background(), &r, now)
		if !r.TopicOnly && !r.Merged {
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
	if l.retiredNow(p) {
		return nil
	}
	_, renewed, err := update(l.Bucket, p, true, func(r *Record) error {
		sessions := l.Subscribers.Sessions(p)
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
