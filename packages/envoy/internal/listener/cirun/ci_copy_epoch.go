package cirun

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	ciCopyStreamCreated = "$JS.EVENT.ADVISORY.STREAM.CREATED." + cievidence.CopiesStream
	ciCopyStreamDeleted = "$JS.EVENT.ADVISORY.STREAM.DELETED." + cievidence.CopiesStream

	// StaleEpochMetric counts the answers of a server that still held a replaced stream.
	StaleEpochMetric = "envoy_listener_ci_copy_stale_epoch_answers_total"
	staleAnswerSkew  = 200 * time.Millisecond
)

// CopyEpoch is when the stream of CI copies was made, which tells a stream from the one that an
// operator put in its place.
type CopyEpoch struct {
	epoch   atomic.Int64
	logger  *logging.Logger
	stale   *metrics.Counter
	conn    atomic.Pointer[nats.Conn]
	witness epochWitness

	requestWait time.Duration

	mu   sync.Mutex
	subs [2]*nats.Subscription
}

// Load returns the last identity read, in Unix microseconds, and 0 while the hub holds no such stream.
func (c *CopyEpoch) Load() int64 { return c.epoch.Load() }

// CopyEpochConfig is what OpenCopyEpoch needs. Stale counts under StaleEpochMetric. RequestWait bounds
// each read of the identity, and zero is 3 s.
type CopyEpochConfig struct {
	Start       *startup.Start
	Client      *bus.Client
	Logger      *logging.Logger
	Stale       *metrics.Counter
	RequestWait time.Duration
}

// OpenCopyEpoch returns once the stream's leader has answered. From then on it reads again at each
// advisory that the stream was made or deleted, and at each new connection.
func OpenCopyEpoch(ctx context.Context, config CopyEpochConfig) *CopyEpoch {
	epoch := &CopyEpoch{logger: config.Logger, stale: config.Stale, requestWait: config.RequestWait}
	config.Client.AddReconnectHook(epoch.bind)
	startup.Run(ciCopyEpochStep(config.Start), func() (struct{}, error) {
		return struct{}{}, epoch.bind(ctx, config.Client.Connection())
	})
	return epoch
}

func ciCopyEpochStep(start *startup.Start) startup.Step {
	return start.ReadStep(startup.WebhookListenerGrant, "CI copies stream", cievidence.CopiesStream, "open the CI copy stream identity")
}

func (c *CopyEpoch) bind(ctx context.Context, conn *nats.Conn) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn.Load() != conn {
		changed := func(*nats.Msg) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.conn.Load() == conn {
				c.logRefreshError(c.read(context.Background()))
			}
		}
		created, err := conn.Subscribe(ciCopyStreamCreated, changed)
		if err != nil {
			return err
		}
		deleted, err := conn.Subscribe(ciCopyStreamDeleted, changed)
		if err != nil {
			_ = created.Unsubscribe()
			return err
		}
		for _, sub := range c.subs {
			if sub != nil {
				_ = sub.Unsubscribe()
			}
		}
		c.subs = [2]*nats.Subscription{created, deleted}
		c.conn.Store(conn)
	}
	return c.read(ctx)
}

// Read asks the copy stream's leader for its epoch (0 when there is no stream)
// and returns the answer. The webhook calls it after each copy's
// acknowledgement, so it sends its own request even while another read holds
// the lock. It stores the answer only when it holds the lock, so stored answers
// keep the order of their requests. It keeps ctx's deadline: the webhook's
// answer waits for it.
func (c *CopyEpoch) Read(ctx context.Context) (int64, error) {
	if !c.mu.TryLock() {
		return c.ask(ctx)
	}
	defer c.mu.Unlock()
	epoch, err := c.ask(ctx)
	if err == nil {
		c.epoch.Store(epoch)
	}
	return epoch, err
}

func (c *CopyEpoch) read(ctx context.Context) error {
	epoch, err := c.ask(ctx)
	if err == nil {
		c.epoch.Store(epoch)
	}
	return err
}

func (c *CopyEpoch) ask(ctx context.Context) (int64, error) {
	conn := c.conn.Load()
	if conn == nil {
		return 0, fmt.Errorf("read %s stream identity: no bound connection", cievidence.CopiesStream)
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(c.requestWait, 3*time.Second))
	defer cancel()
	epoch, sent, err := bus.StreamEpochFromLeader(ctx, conn, cievidence.CopiesStream)
	if err == nil {
		c.reportStale(epoch, sent)
	}
	return epoch, err
}

func (c *CopyEpoch) reportStale(epoch int64, sent time.Time) {
	stale, newer := c.witness.saw(epoch, sent)
	if stale == 0 {
		return
	}
	c.logger.Warn("CI copy stream identity: a read answered the epoch of a replaced stream",
		slog.Int64("stale_epoch", stale), slog.Int64("newer_epoch", newer))
	c.stale.Inc()
}

type epochWitness struct {
	mu     sync.Mutex
	newest int64
	sent   time.Time
}

func (w *epochWitness) saw(epoch int64, sent time.Time) (stale, newer int64) {
	if epoch <= 0 {
		return 0, 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case epoch == w.newest:
		if sent.After(w.sent) {
			w.sent = sent
		}
	case epoch > w.newest:
		if w.newest > 0 && w.sent.After(time.UnixMicro(epoch).Add(staleAnswerSkew)) {
			stale = w.newest
		}
		w.newest, w.sent = epoch, sent
	case sent.After(time.UnixMicro(w.newest).Add(staleAnswerSkew)):
		stale = epoch
	}
	if stale == 0 {
		return 0, 0
	}
	return stale, w.newest
}

func (c *CopyEpoch) logRefreshError(err error) {
	if err != nil {
		c.logger.Warn("CI copy stream identity refresh failed", slog.String("error", err.Error()))
	}
}
