package processor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/intake/selective"
	"github.com/sjawhar/envoy/internal/intake/stores"
)

// pullWait is how long one pull waits for a delivery before it asks again, so a stop is seen
// within it; pullBatch is the most deliveries one pull asks for.
//
// The local prefetch bounds cap unacknowledged deliveries held before materialization admission,
// independent of the server durable's MaxAckPending ceiling. Each byte budget is a multiple of
// prefetchFloor so a stream-maximum delivery always fits once one slot is free.
const (
	pullWait            = 5 * time.Second
	pullBatch           = 100
	GitHubPrefetchLimit = 32
	SlackPrefetchLimit  = 16
	prefetchFloor       = stores.LargestMessage + (8 << 10)
	GitHubPrefetchBytes = 8 * prefetchFloor
	SlackPrefetchBytes  = 4 * prefetchFloor
)

func routePrefetchBounds(route delivery.Route) (msgs, bytes int) {
	if route == delivery.Slack {
		return SlackPrefetchLimit, SlackPrefetchBytes
	}
	return GitHubPrefetchLimit, GitHubPrefetchBytes
}

// prefetchBudget bounds live prefetched deliveries per route by both message count and wire bytes.
type prefetchBudget struct {
	mu       sync.Mutex
	wake     chan struct{}
	maxMsgs  int
	maxBytes int
	inMsgs   int
	inBytes  int
}

func newPrefetchBudget(maxMsgs, maxBytes int) *prefetchBudget {
	return &prefetchBudget{
		wake:     make(chan struct{}, 1),
		maxMsgs:  maxMsgs,
		maxBytes: maxBytes,
	}
}

func (b *prefetchBudget) notify() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func (b *prefetchBudget) reserve(ctx context.Context) (asked, maxBytes int, err error) {
	for {
		b.mu.Lock()
		availMsgs := b.maxMsgs - b.inMsgs
		availBytes := b.maxBytes - b.inBytes
		if availMsgs > 0 && availBytes >= prefetchFloor {
			asked = min(availMsgs, pullBatch)
			maxBytes = availBytes
			b.inMsgs += asked
			b.inBytes += maxBytes
			b.mu.Unlock()
			return asked, maxBytes, nil
		}
		b.mu.Unlock()
		select {
		case <-b.wake:
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		}
	}
}

func (b *prefetchBudget) settle(asked, reservedBytes int, msgs []*nats.Msg) []int {
	sizes := make([]int, len(msgs))
	usedBytes := 0
	for i, msg := range msgs {
		size := max(1, msg.Size())
		sizes[i] = size
		usedBytes += size
	}
	b.mu.Lock()
	b.inMsgs -= asked - len(msgs)
	b.inBytes -= reservedBytes
	b.inBytes += usedBytes
	if b.maxMsgs-b.inMsgs > 0 && b.maxBytes-b.inBytes >= prefetchFloor {
		b.notify()
	}
	b.mu.Unlock()
	return sizes
}

func (b *prefetchBudget) setLimit(maxMsgs int) {
	b.mu.Lock()
	b.maxMsgs = maxMsgs
	if b.maxMsgs-b.inMsgs > 0 && b.maxBytes-b.inBytes >= prefetchFloor {
		b.notify()
	}
	b.mu.Unlock()
}

func (b *prefetchBudget) release(size int) {
	b.mu.Lock()
	b.inMsgs--
	b.inBytes -= size
	b.notify()
	b.mu.Unlock()
}

// defaultMentionTrigger is the listener's mention trigger where ENVOY_GITHUB_MENTION_TRIGGER is
// empty (webhook.GitHubHandler).
const defaultMentionTrigger = "@legion"

// The processor's lines beside the listener's words (failureLines, publishedLine).
const (
	// MalformedLine is written for each delivery whose body does not decode, with its sender's id.
	MalformedLine = "intake delivery malformed"
	// StoreFullLine is written at ERROR the first time in the process a write of the processor
	// meets a full store, naming the store.
	StoreFullLine = "intake store full"
	// UnlistedHookLine is written at ERROR for each stored GitHub delivery whose hook is not on
	// the hook list, with its hook and its sender's id.
	UnlistedHookLine = "intake delivery from an unlisted hook"
	// publishedLine is the listener's `github published` line, one for each topic an envelope of a
	// GitHub delivery was published on.
	publishedLine = "github published"
)

// errMalformed is wrapped by the error of a delivery that has no envelope to publish however often
// it is tried: its body does not decode, or the mapper made an envelope that is not one.
var errMalformed = errors.New("malformed")

// pull takes route's stored deliveries through its durable until ctx ends, and hands each to a
// handling of its own under work, which records into ci, so a delivery whose step waits to be
// tried again holds no other delivery up, and a delivery taken before ctx ended is processed to
// its end unless work ends too; the durable's own bound of unacknowledged deliveries bounds how
// many it holds. A pull that fails is bound again after a backoff.
func (p *Processor) pull(ctx, work context.Context, route delivery.Route, ci CIRecorder, handling *sync.WaitGroup) {
	maxMsgs, maxBytes := routePrefetchBounds(route)
	budget := newPrefetchBudget(maxMsgs, maxBytes)
	for failures := 0; ctx.Err() == nil; {
		progressed, err := p.pullFrom(ctx, work, route, ci, handling, budget)
		if ctx.Err() != nil {
			return
		}
		if progressed {
			failures = 0
		}
		failures++
		wait := retryBackoff(failures)
		p.config.Logger.Warn("intake pull failed",
			slog.String("route", string(route)), slog.String("durable", delivery.Durable(route)),
			slog.String("error", err.Error()), slog.Duration("retry_in", wait))
		if p.config.Clock.Sleep(ctx, wait) != nil {
			return
		}
	}
}

// pullFrom binds route's durable and pulls from it until ctx ends or a pull fails. It asks for as
// many deliveries as it has room to hold, up to the durable's bound of unacknowledged deliveries
// and the shared per-route local prefetch budget that persists across rebinds while prior handlers
// finish on work.
func (p *Processor) pullFrom(ctx, work context.Context, route delivery.Route, ci CIRecorder, handling *sync.WaitGroup, budget *prefetchBudget) (bool, error) {
	js := p.config.Bus.JS()
	durable := delivery.Durable(route)
	info, err := js.ConsumerInfo(bus.IntakeDeliveriesStream, durable, nats.Context(ctx))
	if err != nil {
		return false, fmt.Errorf("read the durable %s: %w", durable, err)
	}
	ackWait := info.Config.AckWait
	if ackWait <= 0 {
		ackWait = stores.AckWait
	}
	maxMsgs, maxBytes := routePrefetchBounds(route)
	limit := min(max(1, info.Config.MaxAckPending), maxMsgs)
	budget.setLimit(limit)
	p.fullMu.Lock()
	p.routeBounds[route] = limit
	p.routeByteBounds[route] = maxBytes
	p.fullMu.Unlock()
	progressed := false
	for {
		asked, byteBudget, err := budget.reserve(ctx)
		if err != nil {
			return progressed, err
		}
		waiting, cancel := context.WithTimeout(ctx, pullWait)
		msgs, err := stores.FetchPull(waiting, p.config.Bus.Connection(), bus.IntakeDeliveriesStream, durable, asked, byteBudget)
		cancel()
		sizes := budget.settle(asked, byteBudget, msgs)
		if len(msgs) > 0 {
			progressed = true
		}
		for i, msg := range msgs {
			size := sizes[i]
			handling.Add(1)
			go func() {
				defer handling.Done()
				defer budget.release(size)
				p.handle(work, route, msg, size, ci, ackWait)
			}()
		}
		switch {
		case ctx.Err() != nil:
			return progressed, ctx.Err()
		case err == nil, errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrTimeout):
			progressed = true
		default:
			return progressed, fmt.Errorf("pull from the durable %s: %w", durable, err)
		}
	}
}

// retryBackoff is how long a step waits after its tries-th failure: a second, doubled after each
// failure, to at most MaxRetryBackoff.
func retryBackoff(tries int) time.Duration {
	if tries > 6 {
		return MaxRetryBackoff
	}
	return min(time.Second<<(tries-1), MaxRetryBackoff)
}

// handling is one delivery the processor holds, from its take to its acknowledgement.
type handling struct {
	p       *Processor
	route   delivery.Route
	msg     *nats.Msg
	msgSize int
	ci      CIRecorder
	// read says the delivery has been read whole once, so its age was judged (lateCopy).
	read bool
	// fullHeld is true after this delivery first met the full held bucket.
	fullHeld bool
	// ciDone says the CI lane has taken the delivery (pending.Lane.Handle): its publications
	// published, its copy stored or its gap counted, so a later try of a step that failed after
	// it neither publishes nor copies it again.
	ciDone bool
	// malformedCounted says the delivery has been counted malformed, with its gap where it carries
	// CI-lane publications, so a try of its acknowledgement again counts it no more.
	malformedCounted bool
	// callbackDiagnosed belongs to this handling, not the acknowledgement
	// attempt or the process-wide failure cache.
	callbackDiagnosed bool
	// materialized drops a held replay's body and slot before network publication.
	materialized func()
}

// handle processes msg, a delivery of route, to its acknowledgement, trying each step that fails
// again after a backoff (retryBackoff), with no age limit, and sending a progress acknowledgement
// each third of the durable's acknowledgement wait meanwhile, so the durable does not give the
// delivery again while it is in hand. A ctx that ends leaves it unacknowledged.
func (p *Processor) handle(ctx context.Context, route delivery.Route, msg *nats.Msg, msgSize int, ci CIRecorder, ackWait time.Duration) {
	stop := keepInProgress(msg, ackWait)
	defer stop()
	h := &handling{p: p, route: route, msg: msg, msgSize: msgSize, ci: ci}
	for tries := 1; ; tries++ {
		if h.try(ctx) == nil || ctx.Err() != nil {
			return
		}
		if p.config.Clock.Sleep(ctx, retryBackoff(tries)) != nil {
			return
		}
	}
}

// keepInProgress sends msg's progress acknowledgement each third of ackWait until stop is called.
// It runs on the wall clock, since the acknowledgement wait it holds off is the server's.
func keepInProgress(msg *nats.Msg, ackWait time.Duration) (stop func()) {
	ticker := time.NewTicker(ackWait / 3)
	done := make(chan struct{})
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = msg.InProgress()
			case <-done:
				return
			}
		}
	}()
	return func() { close(done) }
}

// try is one try of the delivery: it reads it whole, maps it, records each CI observation and
// publishes each envelope, has the CI lane take a GitHub delivery (pending.Lane.Handle), and
// acknowledges it. A nil error is a delivery acknowledged: processed, malformed, or held where an
// envelope was refused for good. Any other step that fails is logged and answers its error, and
// the delivery is tried again.
func (h *handling) try(ctx context.Context) error {
	p := h.p
	orderAt, key := time.Time{}, h.msg.Subject
	if metadata, err := h.msg.Metadata(); err == nil {
		orderAt = metadata.Timestamp
		key = fmt.Sprintf("%020d", metadata.Sequence.Stream)
	}
	release, err := p.admission.Acquire(ctx, h.route, admission.Incoming, orderAt, key)
	if err != nil {
		return err
	}
	defer release()
	d, err := delivery.Read(ctx, h.msg, p.bodies.Objects())
	if errors.Is(err, nats.ErrObjectNotFound) {
		if err := h.acknowledge(ctx, d); err != nil {
			return err
		}
		p.processed.Inc([2]string{"route", string(d.Route)}, [2]string{"outcome", BodyAbsent})
		p.config.Logger.Error("intake delivery body absent", slog.String("delivery", receiptLabel(d)),
			slog.String("route", string(d.Route)), slog.String("object", d.Object))
		return nil
	}
	if errors.Is(err, delivery.ErrUnreadable) {
		return h.malformed(ctx, d, err)
	}
	if err != nil {
		p.config.Logger.Warn("intake delivery read failed",
			slog.String("route", string(h.route)), slog.String("subject", h.msg.Subject), slog.String("error", err.Error()))
		return err
	}
	if !h.read {
		h.read = true
		p.judgeAge(d)
		p.judgeHook(d)
	}
	if p.afterBodyRead != nil {
		p.afterBodyRead(ctx, admission.Incoming, d)
	}
	payload, err := decodeBody(d)
	if err != nil {
		return h.malformed(ctx, d, fmt.Errorf("%w: the body does not decode: %w", errMalformed, err))
	}
	var refusal error
	if d.Route == delivery.Slack {
		refusal, err = h.slack(ctx, d, payload)
	} else {
		refusal, err = h.github(ctx, d, payload)
	}
	switch {
	case errors.Is(err, errMalformed):
		return h.malformed(ctx, d, err)
	case err != nil:
		return err
	}
	if d.Route == delivery.GitHub && !h.ciDone {
		if err := p.lane.Handle(ctx, h.msg, d); err != nil {
			if errors.Is(err, pending.ErrWithholdAckControl) {
				return nil
			}
			return err
		}
		h.ciDone = true
	}
	if refusal != nil {
		if d.Object != "" {
			d.Body = nil
			release()
		}
		return h.hold(ctx, d, refusal)
	}
	d.Body = nil
	release()
	if err := h.acknowledge(ctx, d); err != nil {
		return err
	}
	p.processed.Inc([2]string{"route", string(d.Route)}, [2]string{"outcome", Processed})
	if d.Object != "" {
		if err := p.bodies.Delete(ctx, d.Object); err != nil {
			p.config.Logger.Warn("intake object delete failed", slog.String("route", string(d.Route)),
				slog.String("delivery", receiptLabel(d)), slog.String("object", d.Object), slog.String("error", err.Error()))
		}
	}
	return nil
}

// decodeBody is shared by incoming processing and held replay. Decode validates
// the entire body before any route/event gate, including unconsumed numbers.
func decodeBody(d delivery.Delivery) (map[string]any, error) {
	return selective.Decode(d.Body, string(d.Route), d.Event)
}

// receiptLabel never invents a sender. Only validated empty-sender receipts
// have a token to use in logs; unreadable messages retain their subject/error.
func receiptLabel(d delivery.Delivery) string {
	identity, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
	if err != nil {
		return ""
	}
	if d.SenderID != "" {
		return d.SenderID
	}
	return identity.Token()
}

// judgeAge counts d by its hook where the processor takes it more than LateCopyAge after the
// receiver stored it: ENVOY_NOTIFICATIONS keeps a publication id no longer than that, so such a
// copy's envelopes can publish again.
func (p *Processor) judgeAge(d delivery.Delivery) {
	if age := p.config.Clock.Now().Sub(d.Received); age > LateCopyAge {
		p.lateCopies.Inc([2]string{"hook", d.Hook})
		p.config.Logger.Warn("intake late copy", slog.String("route", string(d.Route)), slog.String("delivery", receiptLabel(d)),
			slog.String("hook", d.Hook), slog.Duration("age", age))
	}
}

// judgeHook counts by its hook, and logs at ERROR, a GitHub delivery whose hook, the
// X-GitHub-Hook-ID the receiver stored with it, is not on the hook list (R12). The count is an
// alarm, not a refusal: the delivery is processed as any other.
func (p *Processor) judgeHook(d delivery.Delivery) {
	if d.Route != delivery.GitHub {
		return
	}
	if _, listed := p.config.Hooks.Lookup(d.Hook); listed {
		return
	}
	p.unlistedHooks.Inc([2]string{"hook", d.Hook})
	p.config.Logger.Error(UnlistedHookLine, slog.String("delivery", d.SenderID), slog.String("hook", d.Hook),
		slog.String("event", d.Event))
}

// github maps a GitHub delivery as the listener's GitHub route does (webhook.GitHubHandler):
// where the delivery carries CI observations it records each, a check suite's with RecordSuite
// and a check run's with Record once the verdict App's rule keeps it, and publishes nothing;
// otherwise it publishes each envelope of contracts.GithubEnvelopes, and a pull_request delivery
// once published names its pull request's state and head in the processor's record of pull
// requests (reads.Pulls), which orders the reads. It answers the refusal of an envelope NATS
// refuses for good, or the error of a step that failed, each logged.
func (h *handling) github(ctx context.Context, d delivery.Delivery, payload map[string]any) (refusal, err error) {
	p := h.p
	verdictApp := p.config.VerdictAppID
	observed, err := visitGithubCIObservations(d, payload, verdictApp, func(o contracts.CIObservation) error {
		if o.CheckName == "" {
			if _, err := h.ci.RecordSuite(ctx, o); err != nil {
				p.failed(d, "github ci suite record", bus.CIStateBucket, err)
				return err
			}
			return nil
		}
		switch contracts.ReviewerVerdictDecision(o.CheckName, o.AppID, verdictApp) {
		case contracts.VerdictNoVerdictApp:
			p.config.Logger.Warn("github ci verdict dropped: ENVOY_VERDICT_APP_ID is not configured",
				slog.String("check", o.CheckName), slog.String("app_id", o.AppID), slog.String("pr", o.Number))
			return nil
		case contracts.VerdictUntrusted:
			p.config.Logger.Warn("github ci verdict ignored: untrusted publisher", slog.String("check", o.CheckName),
				slog.String("app_id", o.AppID), slog.String("expected_app_id", verdictApp), slog.String("pr", o.Number))
			return nil
		case contracts.VerdictAppsOwnRun:
			p.config.Logger.Info("ci: left out the verdict App's own legion-verdict run", slog.Uint64("check_run", o.CheckRunID),
				slog.String("app_id", o.AppID), slog.String("repo", o.Owner+"/"+o.Repo), slog.String("sha", o.SHA), slog.String("pr", o.Number))
			return nil
		}
		if _, err := h.ci.Record(ctx, o); err != nil {
			p.failed(d, "github ci record", bus.CIStateBucket, err)
			return err
		}
		return nil
	})
	if observed {
		if err == nil {
			h.mapped(ctx, &d)
		}
		return nil, err
	}
	trigger := p.config.MentionTrigger
	if trigger == "" {
		trigger = defaultMentionTrigger
	}
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event:    d.Event,
		Delivery: d.SenderID,
		Body:     payload,
		EventID:  id.New(),
		TraceID:  id.New(),
	}, trigger)
	action, _ := payload["action"].(string)
	var owner, repo string
	var pull reads.Pull
	if d.Event == "pull_request" && p.pulls != nil {
		owner, repo, pull = reads.PullOf(payload)
	}
	h.mapped(ctx, &d)
	for _, item := range items {
		if err := item.Validate(); err != nil {
			return nil, fmt.Errorf("%w: its envelope on %s is not one: %w", errMalformed, item.Topic, err)
		}
		err := p.config.Publisher.PublishEachWithin(ctx, item, func(topic string, duplicate, resent bool) {
			attrs := []slog.Attr{
				slog.String("delivery", d.SenderID), slog.String("event", d.Event), slog.String("action", action),
				slog.String("topic", topic), slog.String("key", item.DedupeKey), slog.String("hook", d.Hook),
				slog.String("result", publishResult(duplicate, resent)), slog.Bool("resent", resent),
			}
			if d.Event == "merge_group" {
				attrs = append(attrs, mergeGroupAttrs(item.Payload)...)
			}
			p.config.Logger.Info(publishedLine, attrs...)
		})
		if err != nil {
			p.failed(d, "github publish", bus.Stream, err)
			if refusedForGood(err) {
				return err, nil
			}
			return nil, err
		}
	}
	if pull.Number != "" {
		p.pulls.Delivered(owner, repo, pull)
	}
	return nil, nil
}

func (h *handling) mapped(ctx context.Context, d *delivery.Delivery) {
	if h.p.afterMapping != nil {
		h.p.afterMapping(ctx, h.stage(), *d)
	}
	d.Body = nil
	if h.materialized != nil {
		h.materialized()
	}
}

// slack publishes each envelope of a Slack event_callback, as the listener's Slack route does
// (webhook.SlackHandler): an envelope that is not one is left out, and any other event publishes
// nothing.
func (h *handling) slack(ctx context.Context, d delivery.Delivery, payload map[string]any) (refusal, err error) {
	p := h.p
	kind, _ := payload["type"].(string)
	eventID, _ := payload["event_id"].(string)
	if kind != "event_callback" || eventID == "" {
		if kind == "event_callback" && !h.callbackDiagnosed {
			p.config.Logger.Info("intake slack callback without event id", slog.String("route", string(d.Route)),
				slog.String("delivery", receiptLabel(d)))
			h.callbackDiagnosed = true
		}
		h.mapped(ctx, &d)
		return nil, nil
	}
	items := contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: payload, EventID: id.New(), TraceID: id.New()})
	h.mapped(ctx, &d)
	for _, item := range items {
		if item.Validate() != nil {
			continue
		}
		if err := p.config.Publisher.PublishEachWithin(ctx, item, nil); err != nil {
			p.failed(d, "slack publish", bus.Stream, err)
			if refusedForGood(err) {
				return err, nil
			}
			return nil, err
		}
	}
	return nil, nil
}

func (h *handling) stage() admission.Stage {
	if h.materialized != nil {
		return admission.Held
	}
	return admission.Incoming
}

// refusedForGood includes a subject the processor's grant denies.
func refusedForGood(err error) bool {
	return errors.Is(err, bus.ErrRefused) || errors.Is(err, bus.ErrPublishDenied)
}

// publishResult is how a `github published` line names the stream's answer to one publish, as the
// listener's does: duplicate when the stream already held the message from an earlier publish, and
// stored otherwise, a duplicate that answers the bus's resend included.
func publishResult(duplicate, resent bool) string {
	if duplicate && !resent {
		return "duplicate"
	}
	return "stored"
}

// mergeGroupAttrs is what a merge_group envelope's `github published` line carries beside the
// fields every line has, as the listener's does: the group's head and base SHA and ref, and the
// reason GitHub gives for a destroyed group, read from the envelope's payload.
func mergeGroupAttrs(payload string) []slog.Attr {
	var group struct {
		HeadSHA string `json:"head_sha"`
		HeadRef string `json:"head_ref"`
		BaseSHA string `json:"base_sha"`
		BaseRef string `json:"base_ref"`
		Reason  string `json:"reason"`
	}
	_ = json.Unmarshal([]byte(payload), &group)
	return []slog.Attr{
		slog.String("head_sha", group.HeadSHA), slog.String("head_ref", group.HeadRef),
		slog.String("base_sha", group.BaseSHA), slog.String("base_ref", group.BaseRef), slog.String("reason", group.Reason),
	}
}

// malformed acknowledges a delivery that has no envelope to publish, counts it malformed and not
// processed, and logs it with its sender's id where it was read; d is the zero delivery for a
// message no receiver stored. A delivery that carries CI-lane publications is counted as the CI
// lane's gap and logged first (pending.Lane.Malformed), and both counts and both lines come before
// the acknowledgement, so a stop before it loses neither.
func (h *handling) malformed(ctx context.Context, d delivery.Delivery, why error) error {
	p := h.p
	if !h.malformedCounted {
		p.lane.Malformed(d, why)
		p.processed.Inc([2]string{"route", string(h.route)}, [2]string{"outcome", Malformed})
		p.config.Logger.Warn(MalformedLine, appendDeliveryAttr(d,
			slog.String("route", string(h.route)), slog.String("event", d.Event),
			slog.String("subject", h.msg.Subject), slog.String("error", why.Error()))...)
		h.malformedCounted = true
	}
	return h.acknowledge(ctx, d)
}

// hold writes d to the held bucket for the refusal of one of its envelopes for good, and
// acknowledges it only once the bucket has acknowledged that write, or found the delivery held
// already, counting it held. A write the bucket did not take is a step that failed.
func (h *handling) hold(ctx context.Context, d delivery.Delivery, refusal error) error {
	p := h.p
	_, err := p.heldStore.Hold(ctx, d, heldReason(refusal))
	if err != nil {
		if stores.Full(err) {
			p.heldBucketFull(d.Route, err, !h.fullHeld, h.msgSize)
			h.fullHeld = true
		}
		p.config.Logger.Warn("intake hold failed", slog.String("route", string(d.Route)), slog.String("delivery", receiptLabel(d)),
			slog.String("reason", refusal.Error()), slog.String("error", err.Error()))
		return err
	}
	if h.fullHeld {
		p.fullMu.Lock()
		p.heldFull[d.Route]--
		p.heldFullBytes[d.Route] -= h.msgSize
		p.fullMu.Unlock()
		h.fullHeld = false
	}
	if err := h.acknowledge(ctx, d); err != nil {
		return err
	}
	p.processed.Inc([2]string{"route", string(d.Route)}, [2]string{"outcome", Held})
	return nil
}

// acknowledge acknowledges the delivery and waits for the server's answer, so a delivery is
// counted only once its durable has taken the acknowledgement.
func (h *handling) acknowledge(ctx context.Context, d delivery.Delivery) error {
	if err := h.msg.AckSync(nats.Context(ctx)); err != nil {
		h.p.config.Logger.Warn("intake acknowledgement failed", appendDeliveryAttr(d,
			slog.String("route", string(h.route)), slog.String("subject", h.msg.Subject),
			slog.String("error", err.Error()))...)
		return err
	}
	return nil
}

// failed logs a delivery's step that failed in the listener's words, `<action> refused`,
// `<action> failed` or `<action> in process` (failureLines), and counts a write that store, the
// store the step writes, refused for want of room (full).
func (p *Processor) failed(d delivery.Delivery, action, store string, err error) {
	if errors.Is(err, bus.ErrStreamFull) || stores.Full(err) {
		p.full(store, err)
	}
	result := failureResult(err)
	msg := action + " " + result
	level := slog.LevelWarn
	label := ""
	if identity, identityErr := delivery.NewIdentity(d.Route, d.SenderID, d.Digest); identityErr == nil {
		if result != resultInProcess && p.failures.first(identity, msg) {
			level = slog.LevelError
		}
		label = d.SenderID
		if label == "" {
			label = identity.Token()
		}
	}
	p.config.Logger.LogEvent(level, msg, slog.String("error", err.Error()), slog.String("delivery", label),
		slog.String("route", string(d.Route)))
}

func appendDeliveryAttr(d delivery.Delivery, attrs ...slog.Attr) []slog.Attr {
	if label := receiptLabel(d); label != "" {
		attrs = append(attrs, slog.String("delivery", label))
	}
	return attrs
}

// The results a failed step is logged with, the listener's (webhook's failureOutcome).
const (
	resultRefused   = "refused"
	resultFailed    = "failed"
	resultInProcess = "in process"
)

// failureResult is how a failed step is named: refused where NATS refuses it however often it is
// sent (refusedForGood), in process where a clustered stream is still storing an earlier publish
// under the same id, which stores the one copy (bus.ErrDuplicateInProcess), and failed otherwise.
func failureResult(err error) string {
	switch {
	case refusedForGood(err):
		return resultRefused
	case errors.Is(err, bus.ErrDuplicateInProcess):
		return resultInProcess
	}
	return resultFailed
}

// full counts a write store refused for want of room, and logs it at ERROR the first time in the
// process that store refuses one; the write is tried again.
func (p *Processor) full(store string, err error) {
	p.storeFull.Inc([2]string{"store", store})
	p.fullMu.Lock()
	first := !p.fullStores[store]
	p.fullStores[store] = true
	p.fullMu.Unlock()
	if first {
		p.config.Logger.Error(StoreFullLine, slog.String("store", store), slog.String("error", err.Error()))
	}
}

// visitGithubCIObservations is the processor's streamed counterpart of
// contracts.GithubCIObservations. The listener keeps that unchanged slice API.
// The selective payload preserves only array emptiness and the first valid PR;
// each remaining number is read from the original, already validated bytes.
func visitGithubCIObservations(d delivery.Delivery, payload map[string]any, verdictApp string, visit func(contracts.CIObservation) error) (bool, error) {
	if d.Event != "check_run" && d.Event != "check_suite" {
		return false, nil
	}
	object, _ := payload[d.Event].(map[string]any)
	prs, _ := object["pull_requests"].([]any)
	var number string
	if len(prs) > 0 {
		first, _ := prs[0].(map[string]any)
		number = contracts.GithubPRNumber(first["number"])
	}
	fromArray := number != ""
	if !fromArray {
		branch := payloadString(object, "head_branch")
		if d.Event == "check_run" {
			branch = payloadString(object, "check_suite", "head_branch")
		}
		// The anchored refs/pull/([1-9][0-9]*)/head rule, without a second
		// regexp or any conversion through machine-sized integer types.
		if middle, ok := strings.CutPrefix(branch, "refs/pull/"); ok {
			if digits, ok := strings.CutSuffix(middle, "/head"); ok && digits != "" && digits[0] != '0' {
				number = contracts.GithubPRNumber(digits)
			}
		}
		if number == "" {
			return false, nil
		}
	}
	owner := payloadString(payload, "repository", "owner", "login")
	repo := payloadString(payload, "repository", "name")
	if owner == "" || repo == "" {
		if fallbackOwner, fallbackRepo, ok := strings.Cut(payloadString(payload, "repository", "full_name"), "/"); ok {
			if owner == "" {
				owner = fallbackOwner
			}
			if repo == "" {
				repo = fallbackRepo
			}
		}
	}
	if owner == "" {
		owner = "unknown"
	}
	if repo == "" {
		repo = "unknown"
	}
	observation, ok := contracts.GithubCIObservation(d.Event, object, owner, repo, number)
	if !ok {
		return false, nil
	}
	raw := selective.PullRequestArray(d.Body, d.Event)
	if contracts.VerdictAppsOwnSuite(observation, verdictApp) {
		slog.Info(fmt.Sprintf("ci: left out the verdict App's own check suite suite=%s app_id=%s action=%s repo=%s/%s sha=%s pr=%s",
			observation.SuiteID, observation.AppID, payloadString(payload, "action"), owner, repo, observation.SHA, ciPullRequestList(raw, number)))
		return false, nil
	}
	if d.Event == "check_suite" {
		switch payloadString(payload, "action") {
		case "requested", "rerequested":
			return false, nil
		}
		if !contracts.GithubSuiteCanHold(observation.AppID) {
			slog.Info(fmt.Sprintf("ci: left out a check suite whose App cannot hold a head suite=%s app_id=%s action=%s repo=%s/%s sha=%s pr=%s",
				observation.SuiteID, observation.AppID, payloadString(payload, "action"), owner, repo, observation.SHA, ciPullRequestList(raw, number)))
			return false, nil
		}
	}
	if !fromArray {
		return true, visit(observation)
	}
	return true, selective.VisitPullRequestNumbers(raw, func(number string) error {
		observation.Number = number
		return visit(observation)
	})
}

func payloadString(payload map[string]any, keys ...string) string {
	var value any = payload
	for _, key := range keys {
		object, _ := value.(map[string]any)
		value = object[key]
	}
	text, _ := value.(string)
	return text
}

// Dropped suites alone need the complete comma-separated list for their log.
// Normal recording visits numbers directly and never allocates this string.
func ciPullRequestList(raw []byte, fallback string) string {
	var joined strings.Builder
	_ = selective.VisitPullRequestNumbers(raw, func(number string) error {
		if joined.Len() > 0 {
			joined.WriteByte(',')
		}
		joined.WriteString(number)
		return nil
	})
	if joined.Len() == 0 {
		return fallback
	}
	return joined.String()
}
