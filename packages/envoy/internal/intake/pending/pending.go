// Package pending is the CI lane's publish and its failure path (R20 of the intake spec): the
// publication of each GitHub delivery's compact CI observation (internal/intake/cilane) to
// ENVOY_CI_EVENTS from the GitHub durable, the copy of the delivery into ENVOY_INTAKE_CI_PENDING
// when the lane fails, with its body above 512 KiB in envoy_intake_ci_pending_bodies, the pending
// durable's probe and drain of those copies, and the gaps: each delivery whose publications will
// never be published, counted by its reason (GapReasons) and logged with its sender's id.
//
// The lane fails on a full CI stream (bus.ErrCIStreamFull), on a publish the grant denies
// (bus.ErrPublishDenied) and on a publish nothing answered. After a failure, each later delivery is
// copied with no try of the lane, and the pending durable tries one copy at a time, at most once
// every ProbeInterval on the processor's clock, until one is published; then it publishes the
// copies in their stored order and acknowledges each, deleting its pending body after, and once
// the durable holds no copy the GitHub durable tries the lane again. A refusal of one delivery's
// publication (bus.ErrRefused: too large, a subject NATS does not accept, or a projection the
// mapper refuses) is that delivery's gap and no failure of the lane, and so is a copy whose pending
// body is gone. A pending write a full or a silent store refuses is a gap too, so no CI-lane
// failure holds a delivery in its durable for more than one publish and no CI-lane failure writes
// the held bucket. A pull that finds the pending durable gone makes no more copies: each later
// delivery that needs one is the gap durable_absent.
package pending

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/cilane"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Publisher publishes one CI-lane envelope to ENVOY_CI_EVENTS and answers the stream's
// acknowledgement, as bus.Client's PublishCIObservation does, within its own bound.
type Publisher interface {
	PublishCIObservation(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)
}

// The lane's metrics (the spec's "Names a reader needs").
const (
	// PublishedMetric counts by kind each CI-lane publication ENVOY_CI_EVENTS acknowledged, from
	// the GitHub durable or from a pending copy.
	PublishedMetric = "envoy_intake_ci_published_total"
	// PendingCopiesMetric is the copies in ENVOY_INTAKE_CI_PENDING the pending durable has not
	// acknowledged, read from its consumer info at each scrape.
	PendingCopiesMetric = "envoy_intake_ci_pending_copies"
	// GapsMetric counts by hook and reason each delivery whose CI-lane publications will never be
	// published.
	GapsMetric = "envoy_intake_ci_gaps_total"
)

// The lane's lines.
const (
	// GapLine is written for each gap, with the delivery's sender's id, its hook, its kind and the
	// reason: at ERROR, but for the second and later delivery of a run of pending writes that
	// failed, which are written at WARN.
	GapLine = "intake ci gap"
	// LaneFailedLine is written at ERROR each time the lane fails while it was working.
	LaneFailedLine = "intake ci lane failed"
	// LaneRestoredLine is written once the copies have drained and the GitHub durable tries the
	// lane again.
	LaneRestoredLine = "intake ci lane restored"
	// DurableAbsentLine is written at ERROR when a pull finds the pending durable gone.
	DurableAbsentLine = "intake ci pending durable absent"
)

// The reasons GapsMetric counts.
const (
	// TooLarge, BadSubject and ProjectionRefused are a refusal of one delivery's publication: a
	// publication too large, a subject NATS does not accept, and a projection the mapper refuses,
	// a malformed body of a CI kind among them.
	TooLarge          = "too_large"
	BadSubject        = "bad_subject"
	ProjectionRefused = "projection_refused"
	// BodyAbsent is a copy whose pending body is gone.
	BodyAbsent = "body_absent"
	// PendingFull and PendingBodyFull are a copy and a pending body a full store refused.
	PendingFull     = "pending_full"
	PendingBodyFull = "pending_body_full"
	// PendingUnstored and PendingBodyUnstored are a copy and a pending body whose store did not
	// store the write within WriteBound, for any other reason.
	PendingUnstored     = "pending_unstored"
	PendingBodyUnstored = "pending_body_unstored"
	// DurableAbsent is a delivery that needed a copy once a pull found the pending durable gone.
	DurableAbsent = "durable_absent"
)

// GapReasons is every reason GapsMetric counts, so a test that walks them covers a reason added
// later.
func GapReasons() []string {
	return []string{TooLarge, BadSubject, ProjectionRefused, BodyAbsent, PendingFull, PendingBodyFull, PendingUnstored, PendingBodyUnstored, DurableAbsent}
}

// ProbeInterval is the least time, on the processor's clock, between the start of a try of the
// lane that failed and the pending durable's next try.
const ProbeInterval = 10 * time.Second

// WriteBound bounds each write of a copy and of its pending body, the bus's publish bound.
const WriteBound = 5 * time.Second

// BodyHeader names, on a copy whose body is above delivery.InlineLimit, its pending body: the
// object name of the stored delivery with the copy's own id added.
const BodyHeader = "Envoy-Intake-Pending-Body"

// DrainBatch caps the number of copies held by one pull, independently of the durable's
// unacknowledged ceiling. Publication and confirmed acknowledgement remain serial.
const DrainBatch = 32

// DrainBytes is the pull's max_bytes budget: eight copies at the pending stream's
// stores.LargestMessage limit (1 MiB of headers and data), each with 8 KiB for its subject and
// acknowledgement subject. Those subjects fit within NATS's 4 KiB control-line limit each, so
// even a stream-maximum copy fits. The server counts both subjects, headers and data against
// max_bytes and ends the request before a copy would exceed its remaining budget.
const DrainBytes = 8 * (stores.LargestMessage + (8 << 10))

// The pending durable's pull and consumer-info read bounds.
const (
	pullWait     = 5 * time.Second
	consumerRead = 2 * time.Second
)

// Subject is the subject of a copy of the stored GitHub delivery of the sender's token token and
// attempt, copyID being the copy's own NUID (at most 22 bytes):
// envoy.intake.ci-pending.github.<token>.<attempt>.<copy>, so two copies never share a subject.
func Subject(token, attempt, copyID string) string {
	return bus.IntakeCIPendingSubjects + "." + string(delivery.GitHub) + "." + token + "." + attempt + "." + copyID
}

// BodyName is the name of the pending body of the copy copyID of a stored delivery whose object
// is object: the body store's name with the copy's own id added.
func BodyName(object, copyID string) string { return object + "." + copyID }

const (
	subjectIDLimit = 22
	tokenLength    = 32
)

// parseSubject reads a copy's sender token, attempt id and copy id, refusing a part outside its
// byte limit. The token is exactly 32 bytes of lowercase hex; each id is at most 22 bytes.
func parseSubject(subject string) (token, attempt, copyID string, err error) {
	rest, ok := strings.CutPrefix(subject, bus.IntakeCIPendingSubjects+"."+string(delivery.GitHub)+".")
	if !ok {
		return "", "", "", errors.New("the subject has no pending GitHub prefix")
	}
	token, rest, ok = strings.Cut(rest, ".")
	if !ok {
		return "", "", "", errors.New("the subject needs a token, an attempt id and a copy id")
	}
	attempt, copyID, ok = strings.Cut(rest, ".")
	if !ok {
		return "", "", "", errors.New("the subject needs a token, an attempt id and a copy id")
	}
	if strings.Contains(copyID, ".") {
		return "", "", "", errors.New("the copy id must not hold a dot")
	}
	if !delivery.ValidToken(delivery.GitHub, token) {
		return "", "", "", fmt.Errorf("the token must be %d bytes of lowercase hex", tokenLength)
	}
	if len(attempt) == 0 || len(attempt) > subjectIDLimit {
		return "", "", "", fmt.Errorf("the attempt id must be 1 to %d bytes", subjectIDLimit)
	}
	if len(copyID) == 0 || len(copyID) > subjectIDLimit {
		return "", "", "", fmt.Errorf("the copy id must be 1 to %d bytes", subjectIDLimit)
	}
	return token, attempt, copyID, nil
}

// Config is one processor's CI lane.
type Config struct {
	// Bus is the processor's NATS client: the pending stream's writes and the pending durable's
	// pull and consumer info go through it.
	Bus *bus.Client
	// Publisher publishes the lane's envelopes; Bus where nil.
	Publisher Publisher
	// Bodies is the pending body store, envoy_intake_ci_pending_bodies.
	Bodies *bodies.Store
	// Hooks is the hook list: the lane publishes the deliveries of the App it names.
	Hooks hooks.List
	// Clock is the processor's clock, which the probe's pace is read on.
	Clock clock.Clock
	// Logger and Metrics take the lane's lines and metrics.
	Logger  *logging.Logger
	Metrics *metrics.Registry
	// Full counts and logs a write a full store refused, by the store's name.
	Full func(store string, err error)
}

// state is the lane's state: working, failed (the probe's pace holds) or draining (a probe
// published, and the copies publish one after another).
type state int

const (
	working state = iota
	failed
	draining
)

// Lane is one processor's CI lane.
type Lane struct {
	config          Config
	published, gaps *metrics.Counter

	mu    sync.Mutex
	state state
	// lastTry is the start, on the processor's clock, of the latest try of the lane that failed.
	lastTry time.Time

	// durableAbsent is set once a pull finds the pending durable gone, and cleared once a pull
	// binds it again.
	durableAbsent atomic.Bool
	// writesFailing is set by a pending write that failed and cleared by one stored, so the first
	// failed write of each run is logged at ERROR and the rest at WARN.
	writesFailing atomic.Bool
}

// New is the lane config describes.
func New(config Config) (*Lane, error) {
	if config.Bus == nil || config.Bodies == nil {
		return nil, errors.New("intake ci lane: no NATS client or no pending body store")
	}
	if config.Publisher == nil {
		config.Publisher = config.Bus
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = logging.New("intake")
	}
	if config.Metrics == nil {
		config.Metrics = metrics.New()
	}
	if config.Full == nil {
		config.Full = func(string, error) {}
	}
	l := &Lane{
		config:    config,
		published: config.Metrics.NewCounter(PublishedMetric, "CI-lane publications ENVOY_CI_EVENTS acknowledged, by kind."),
		gaps:      config.Metrics.NewCounter(GapsMetric, "Deliveries whose CI-lane publications will never be published, by hook and reason."),
	}
	config.Metrics.NewOptionalGaugeFunc(PendingCopiesMetric, "Copies in ENVOY_INTAKE_CI_PENDING the pending durable has not acknowledged.", l.pendingCopies)
	return l, nil
}

// carries reports whether d has CI-lane publications: a GitHub delivery of a kind the lane
// publishes, of any action and from any repository, from the App the hook list names.
func (l *Lane) carries(d delivery.Delivery) bool {
	if d.Route != delivery.GitHub || !cilane.IsKind(d.Event) {
		return false
	}
	hook, listed := l.config.Hooks.Lookup(d.Hook)
	return listed && hook.Kind == hooks.App
}

var ErrWithholdAckControl = errors.New("control: withhold delivery acknowledgement while CI lane fails")

// Handle publishes d's CI-lane publications, d being read whole from stored, its message of the
// delivery stream; the processor calls it once per GitHub delivery, after the GitHub lane's
// envelopes and the CI record, with d's body and parsed map unchanged. It returns nil once d may be
// acknowledged: its publication acknowledged, its copy and its pending body stored, or its gap
// counted and logged. It returns an error only once ctx has ended, leaving d to its durable.
func (l *Lane) Handle(ctx context.Context, stored *nats.Msg, d delivery.Delivery) error {
	if !l.carries(d) {
		return nil
	}
	if l.copying() {
		return ErrWithholdAckControl
	}
	item, err := cilane.Envelope(d.Event, d.SenderID, d.Body)
	if err != nil {
		l.gap(d, ProjectionRefused, err, slog.LevelError)
		return nil
	}
	switch tried, err := l.publish(ctx, d, item); {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case refused(err):
		l.gap(d, refusalReason(err), err, slog.LevelError)
		return nil
	default:
		l.fail(tried, d, err)
		return ErrWithholdAckControl
	}
}

// Malformed counts d, whose body does not decode, as the gap ProjectionRefused where it carries
// CI-lane publications, before the processor acknowledges it: no copy of the same body would
// project.
func (l *Lane) Malformed(d delivery.Delivery, why error) {
	if l.carries(d) {
		l.gap(d, ProjectionRefused, why, slog.LevelError)
	}
}

// publish publishes item, d's observation, and counts it by kind once ENVOY_CI_EVENTS has
// acknowledged it. It answers the start of its try on the processor's clock.
func (l *Lane) publish(ctx context.Context, d delivery.Delivery, item contracts.Envelope) (time.Time, error) {
	tried := l.config.Clock.Now()
	if _, err := l.config.Publisher.PublishCIObservation(ctx, item); err != nil {
		return tried, err
	}
	l.published.Inc([2]string{"kind", d.Event})
	return tried, nil
}

// refused reports whether err is a refusal of one delivery's publication, which every copy of the
// same body would meet.
func refused(err error) bool { return errors.Is(err, bus.ErrRefused) }

// refusalReason is the gap reason of a refusal of one delivery's publication.
func refusalReason(err error) string {
	switch {
	case errors.Is(err, cilane.ErrUnprojectable):
		return ProjectionRefused
	case errors.Is(err, bus.ErrInvalidSubject):
		return BadSubject
	case errors.Is(err, bus.ErrTooLarge):
		return TooLarge
	}
	return ProjectionRefused
}

// copying reports whether a delivery is copied with no try of the lane: the lane failed, and its
// copies have not drained.
func (l *Lane) copying() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state != working
}

// fail marks the lane failed by err, met by d's try that started at tried, logging the failure at
// ERROR where the lane was working or draining.
func (l *Lane) fail(tried time.Time, d delivery.Delivery, err error) {
	l.mu.Lock()
	was := l.state
	l.state = failed
	if tried.After(l.lastTry) {
		l.lastTry = tried
	}
	l.mu.Unlock()
	if was != failed {
		l.config.Logger.Error(LaneFailedLine, slog.String("delivery", d.SenderID), slog.String("hook", d.Hook),
			slog.String("kind", d.Event), slog.String("error", err.Error()))
	}
}

// gap counts d as a gap of reason and logs it at level with its sender's id.
func (l *Lane) gap(d delivery.Delivery, reason string, why error, level slog.Level) {
	l.gaps.Inc([2]string{"hook", d.Hook}, [2]string{"reason", reason})
	l.config.Logger.LogEvent(level, GapLine, slog.String("delivery", d.SenderID), slog.String("hook", d.Hook),
		slog.String("kind", d.Event), slog.String("reason", reason), slog.String("error", why.Error()))
}

// writeGap is the gap of a pending write that failed: logged at ERROR where it is the first of a
// run of such writes, and at WARN after it.
func (l *Lane) writeGap(d delivery.Delivery, reason string, why error) {
	level := slog.LevelWarn
	if !l.writesFailing.Swap(true) {
		level = slog.LevelError
	}
	l.gap(d, reason, why, level)
}

// errDurableAbsent is the gap DurableAbsent's error.
var errDurableAbsent = errors.New("a pull found the pending durable " + bus.IntakeCIPendingDurable + " gone, so no copy is made")

// copy copies d, read whole from stored, into the pending stream: its body above
// delivery.InlineLimit first into the pending body store, under BodyName with the copy's own id,
// then stored's content and headers on the copy's own subject (Subject), naming that body. It
// returns nil once both writes are acknowledged, or once a write that failed is counted as its gap,
// and an error only once ctx has ended.
func (l *Lane) copy(ctx context.Context, stored *nats.Msg, d delivery.Delivery) error {
	if l.durableAbsent.Load() {
		l.gap(d, DurableAbsent, errDurableAbsent, slog.LevelError)
		return nil
	}
	identity, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
	if err != nil {
		return err
	}
	copyID := nuid.Next()
	body := ""
	if d.Object != "" {
		body = BodyName(d.Object, copyID)
		writing, cancel := context.WithTimeout(ctx, WriteBound)
		err := l.config.Bodies.Put(writing, body, d.Body)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			reason := PendingBodyUnstored
			if stores.Full(err) {
				l.config.Full(bus.IntakeCIPendingBodiesBucket, err)
				reason = PendingBodyFull
			}
			l.writeGap(d, reason, err)
			// No copy names the body, and a put a full store refused part way can leave its meta
			// record, which nats.go writes beside its chunks: the two purges remove what it left.
			l.dropBody(ctx, d, body)
			return nil
		}
	}
	writing, cancel := context.WithTimeout(ctx, WriteBound)
	defer cancel()
	_, err = l.config.Bus.JS().PublishMsg(copyMessage(stored, d, identity, copyID, body), nats.Context(writing))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reason := PendingUnstored
		if stores.Full(err) {
			l.config.Full(bus.IntakeCIPendingStream, err)
			reason = PendingFull
		}
		l.writeGap(d, reason, err)
		var answered *nats.APIError
		if body != "" && errors.As(err, &answered) {
			// The stream answered that it stored nothing, so no copy names the body.
			l.dropBody(ctx, d, body)
		}
		return nil
	}
	l.writesFailing.Store(false)
	return nil
}

// dropBody deletes the pending body of d that no copy names, within WriteBound: two purges, which
// write nothing, so a full store takes them. A delete that fails leaves the body to the reclaim.
func (l *Lane) dropBody(ctx context.Context, d delivery.Delivery, body string) {
	deleting, cancel := context.WithTimeout(ctx, WriteBound)
	defer cancel()
	if err := l.config.Bodies.Delete(deleting, body); err != nil {
		l.config.Logger.Warn("intake ci pending body delete failed", slog.String("delivery", d.SenderID), slog.String("body", body), slog.String("error", err.Error()))
	}
}

// copyMessage is the copy copyID of d, stored being its message of the delivery stream: stored's
// content and headers, but for NATS's own, under its own message id, expecting the pending stream,
// and naming body, its pending body, where it has one.
func copyMessage(stored *nats.Msg, d delivery.Delivery, identity delivery.Identity, copyID, body string) *nats.Msg {
	token := identity.Token()
	header := ownHeaders(stored.Header)
	header.Set(nats.MsgIdHdr, string(delivery.GitHub)+"."+token+"."+d.Attempt+"."+copyID)
	header.Set(nats.ExpectedStreamHdr, bus.IntakeCIPendingStream)
	if body != "" {
		header.Set(BodyHeader, body)
	}
	return &nats.Msg{Subject: Subject(token, d.Attempt, copyID), Header: header, Data: stored.Data}
}

// ownHeaders is header without NATS's own headers (Nats-Msg-Id, the expected-stream and
// expected-sequence headers among them), each value copied.
func ownHeaders(header nats.Header) nats.Header {
	own := nats.Header{}
	for name, values := range header {
		if !strings.HasPrefix(name, "Nats-") {
			own[name] = append([]string(nil), values...)
		}
	}
	return own
}

// errNotACopy is wrapped by the error of a pending message that is no copy this lane made.
var errNotACopy = errors.New("not a pending copy")

// readCopy is the delivery msg, a copy of the pending stream, holds, with its body read back whole
// from the pending body that the copy names where it is large, and that name. The copy's content
// and headers are read back as the delivery stream's message they were copied from, through
// delivery.Read, so a copy is held to the same reading as a stored delivery.
func readCopy(ctx context.Context, msg *nats.Msg, objects nats.ObjectStore) (delivery.Delivery, string, error) {
	token, attempt, copyID, err := parseSubject(msg.Subject)
	if err != nil {
		return delivery.Delivery{}, "", fmt.Errorf("%w: the subject %s: %w", errNotACopy, msg.Subject, err)
	}
	body := msg.Header.Get(BodyHeader)
	header := ownHeaders(msg.Header)
	header.Del(BodyHeader)
	header.Set(nats.MsgIdHdr, string(delivery.GitHub)+"."+token)
	original := &nats.Msg{Subject: bus.IntakeDeliverySubjects + "." + string(delivery.GitHub) + "." + token + "." + attempt, Header: header, Data: msg.Data}
	d, err := delivery.Read(ctx, original, copyBodies{ObjectStore: objects, body: body, copyID: copyID})
	return d, body, err
}

// copyBodies is the pending body store as delivery.Read reads a copy's body: the object of the
// stored delivery is read from the pending body the copy names, which is that object's name with
// the copy's id added.
type copyBodies struct {
	nats.ObjectStore
	body, copyID string
}

func (s copyBodies) Get(name string, opts ...nats.GetObjectOpt) (nats.ObjectResult, error) {
	if s.body == "" || s.body != BodyName(name, s.copyID) {
		return nil, fmt.Errorf("%w: it names the pending body %q, not the copy's of the object %s", errNotACopy, s.body, name)
	}
	return s.ObjectStore.Get(s.body, opts...)
}

// pendingCopies is the gauge PendingCopiesMetric: the copies the pending durable has not delivered
// or not had acknowledged, from its consumer info, 0 where the durable is gone, and no sample where
// the read failed.
func (l *Lane) pendingCopies() (int64, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), consumerRead)
	defer cancel()
	info, err := l.config.Bus.JS().ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable, nats.Context(ctx))
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return 0, true
	}
	if err != nil {
		return 0, false
	}
	return int64(info.NumPending) + int64(info.NumAckPending), true
}
