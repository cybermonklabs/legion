package server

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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	ownerMarksStream   = "KV_" + native.MarksBucket
	ownerMarksDurable  = "envoy-roles-envoy_session_marks"
	ownerMarksFilter   = "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + ">"
	ownerMarksPullWait = 30 * time.Second
)

type ownerMarkPending struct {
	history  roleservice.MarksHistory
	observed native.MarkPosition
	pending  bool
}

type ownerMarksIntake struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	conn   *nats.Conn
	marks  *jsstore.MarksReader
	bucket *jsstore.Bucket
	engine *roleservice.Engine
	logger *slog.Logger
	wake   chan struct{}

	discoverMu sync.Mutex
	calls      sync.WaitGroup
	mu         sync.Mutex
	through    native.MarkPosition
	created    time.Time
	streamID   string
	history    roleservice.MarksHistory
	pending    map[string]ownerMarkPending
	running    bool
	stopped    bool
}

func newOwnerMarksIntake(attempt context.Context, conn *nats.Conn, marks *jsstore.MarksReader, engine *roleservice.Engine, logger *slog.Logger) (*ownerMarksIntake, error) {
	if marks == nil || engine == nil || logger == nil {
		return nil, errors.New("role marks intake requires a marks reader, Engine and logger")
	}
	bucket, err := jsstore.NewBucket(attempt, conn, native.MarksBucket)
	if err != nil {
		return nil, err
	}
	if conn.Opts.InboxPrefix != natsgrant.RoleStorageInbox {
		return nil, errors.New("role marks intake requires the role storage inbox prefix")
	}
	if err := attempt.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(attempt)
	return &ownerMarksIntake{
		ctx: ctx, cancel: cancel, conn: conn, marks: marks, bucket: bucket,
		engine: engine, logger: logger, wake: make(chan struct{}, 1),
		pending: make(map[string]ownerMarkPending),
	}, nil
}

func (m *ownerMarksIntake) active(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := context.Cause(m.ctx); err != nil {
		return err
	}
	if !m.conn.IsConnected() {
		return nats.ErrConnectionClosed
	}
	return nil
}

func (m *ownerMarksIntake) Discover(ctx context.Context) error {
	m.mu.Lock()
	if err := m.active(ctx); err != nil {
		m.mu.Unlock()
		return err
	}
	if m.stopped {
		m.mu.Unlock()
		return context.Canceled
	}
	m.calls.Add(1)
	m.mu.Unlock()
	defer m.calls.Done()

	m.discoverMu.Lock()
	defer m.discoverMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.ctx, cancel)
	defer func() { stop(); cancel() }()
	if err := m.active(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	after := m.through
	m.mu.Unlock()
	opening, err := m.bucket.Info(ctx)
	if err != nil {
		return err
	}
	found, err := m.marks.Discover(ctx, after)
	if err != nil {
		return err
	}
	closing, err := m.bucket.Info(ctx)
	if err != nil {
		return err
	}
	if opening.StreamID != closing.StreamID || !opening.Created.Equal(closing.Created) {
		return fmt.Errorf("%w: role marks stream history changed during discovery", jsstore.ErrMarksUnavailable)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.active(ctx); err != nil {
		return err
	}
	if m.stopped {
		return context.Canceled
	}
	m.history = m.engine.AdoptMarksHistory(closing.StreamID, closing.Created)
	if !m.created.IsZero() && !m.created.Equal(closing.Created) || after.StreamID != found.Through.StreamID || found.Through.Seq < after.Seq {
		clear(m.pending)
	}
	for _, observation := range found.Sessions {
		m.enqueueLocked(observation.Session, observation.Observed)
	}
	m.through = found.Through
	m.created = closing.Created
	m.streamID = closing.StreamID
	for sid, work := range m.pending {
		if !work.pending && ownerMarkCovered(work.observed, m.through) {
			delete(m.pending, sid)
		}
	}
	return nil
}

func ownerMarkCovered(observed, through native.MarkPosition) bool {
	return observed.StreamID == through.StreamID && observed.Seq <= through.Seq
}

func (m *ownerMarksIntake) enqueueLocked(sid string, observed native.MarkPosition) {
	if previous, exists := m.pending[sid]; exists && previous.history == m.history && previous.observed.StreamID == observed.StreamID && previous.observed.Seq >= observed.Seq {
		return
	}
	m.pending[sid] = ownerMarkPending{history: m.history, observed: observed, pending: true}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *ownerMarksIntake) take() (string, ownerMarkPending, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for sid, work := range m.pending {
		if !work.pending {
			continue
		}
		if ownerMarkCovered(work.observed, m.through) {
			delete(m.pending, sid)
		} else {
			work.pending = false
			m.pending[sid] = work
		}
		return sid, work, true
	}
	return "", ownerMarkPending{}, false
}

func (m *ownerMarksIntake) reconcile() {
	for {
		if m.ctx.Err() != nil {
			return
		}
		sid, work, ok := m.take()
		if !ok {
			select {
			case <-m.ctx.Done():
				return
			case <-m.wake:
			}
			continue
		}
		if err := m.engine.ReconcileNoneWaits(m.ctx, sid, work.history, work.observed); err != nil && m.ctx.Err() == nil {
			m.logger.Warn("role marks decision remains owed", "session", sid, "error", err)
		}
	}
}

func (m *ownerMarksIntake) Run() error {
	m.mu.Lock()
	if m.running || m.stopped {
		m.mu.Unlock()
		return errors.New("role marks intake runs only once per attempt")
	}
	m.running = true
	m.mu.Unlock()

	lost := m.conn.StatusChanged(nats.DISCONNECTED, nats.RECONNECTING, nats.CLOSED)
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		defer m.conn.RemoveStatusListener(lost)
		select {
		case <-lost:
			m.cancel(nats.ErrConnectionClosed)
		case <-m.ctx.Done():
		}
	}()
	if !m.conn.IsConnected() {
		m.cancel(nats.ErrConnectionClosed)
	}
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); m.reconcile() }()
	defer func() {
		m.mu.Lock()
		m.stopped = true
		m.mu.Unlock()
		m.cancel(context.Canceled)
		<-workerDone
		<-monitorDone
		m.calls.Wait()
	}()

	watchErr := m.watch()
	if m.ctx.Err() == nil {
		m.logger.Warn("role marks durable unavailable; discovery remains active", "durable", ownerMarksDurable, "error", watchErr)
		<-m.ctx.Done()
	}
	return errors.Join(watchErr, context.Cause(m.ctx))
}

func (m *ownerMarksIntake) watch() error {
	requests := attemptRequests{attempt: m.ctx, conn: m.conn}
	reply, err := requests.RequestWithContext(m.ctx, "$JS.API.CONSUMER.INFO."+ownerMarksStream+"."+ownerMarksDurable, nil)
	if err != nil {
		return fmt.Errorf("read role marks durable %s: %w", ownerMarksDurable, err)
	}
	var info struct {
		nats.ConsumerInfo
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return fmt.Errorf("decode role marks durable %s: %w", ownerMarksDurable, err)
	}
	if info.Error != nil {
		return fmt.Errorf("read role marks durable %s: %w", ownerMarksDurable, info.Error)
	}
	cfg := info.Config
	if info.Stream != ownerMarksStream || info.Name != ownerMarksDurable || cfg.Durable != ownerMarksDurable ||
		cfg.DeliverSubject != "" || cfg.DeliverGroup != "" || cfg.DeliverPolicy != nats.DeliverAllPolicy ||
		cfg.AckPolicy != nats.AckNonePolicy || cfg.FilterSubject != ownerMarksFilter || len(cfg.FilterSubjects) != 0 ||
		cfg.ReplayPolicy != nats.ReplayInstantPolicy {
		return fmt.Errorf("role marks durable %s differs from the provisioned pull/deliver-all/ack-none configuration", ownerMarksDurable)
	}
	history, err := m.bucket.Info(m.ctx)
	if err != nil {
		return err
	}
	if !native.ValidStreamID(history.StreamID) {
		return errors.New("role marks stream has no valid identity")
	}
	inbox := m.conn.NewInbox()
	sub, err := m.conn.SubscribeSync(inbox)
	if err != nil {
		return err
	}
	defer func() { _ = sub.Unsubscribe() }()
	request, err := json.Marshal(struct {
		Batch   int   `json:"batch"`
		Expires int64 `json:"expires"`
	}{Batch: 1, Expires: ownerMarksPullWait.Nanoseconds()})
	if err != nil {
		return err
	}
	for {
		if err := m.active(m.ctx); err != nil {
			return err
		}
		if err := m.conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+ownerMarksStream+"."+ownerMarksDurable, inbox, request); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(m.ctx, ownerMarksPullWait+time.Second)
		var msg *nats.Msg
		for {
			msg, err = sub.NextMsgWithContext(ctx)
			if err != nil || msg.Header.Get("Status") != "100" || len(msg.Data) != 0 {
				break
			}
		}
		cancel()
		if err != nil {
			return fmt.Errorf("pull role marks durable %s: %w", ownerMarksDurable, err)
		}
		if status := msg.Header.Get("Status"); status != "" && len(msg.Data) == 0 {
			if status == "408" {
				continue
			}
			return fmt.Errorf("pull role marks durable %s refused: %s %s", ownerMarksDurable, status, msg.Header.Get("Description"))
		}
		metadata, err := msg.Metadata()
		if err != nil {
			return err
		}
		sid, validSubject := strings.CutPrefix(msg.Subject, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix)
		if !validSubject || !native.ValidNativeSessionID(sid) || metadata.Stream != ownerMarksStream || metadata.Consumer != ownerMarksDurable || metadata.Sequence.Stream == 0 || metadata.Sequence.Stream > native.JSONSequenceMax {
			return errors.New("role marks durable delivered an invalid subject or stream coordinate")
		}
		current, err := m.bucket.Info(m.ctx)
		if err != nil {
			return err
		}
		if current.StreamID != history.StreamID || !current.Created.Equal(history.Created) || current.LastSequence < history.LastSequence || current.LastSequence < metadata.Sequence.Stream {
			return errors.New("role marks stream history changed during a durable delivery")
		}
		history = current
		observed := native.MarkPosition{StreamID: history.StreamID, Seq: metadata.Sequence.Stream}
		m.mu.Lock()
		if err := m.active(m.ctx); err != nil {
			m.mu.Unlock()
			return err
		}
		if !m.created.IsZero() && (!m.created.Equal(history.Created) || m.streamID != history.StreamID) {
			m.mu.Unlock()
			continue
		}
		if m.created.IsZero() {
			m.created = history.Created
			m.streamID = history.StreamID
			m.history = m.engine.AdoptMarksHistory(history.StreamID, history.Created)
		}
		if !ownerMarkCovered(observed, m.through) {
			m.enqueueLocked(sid, observed)
		}
		m.mu.Unlock()
	}
}
