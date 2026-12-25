package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

type wireConn struct {
	net.Conn
	trips *atomic.Int64
	wrote atomic.Bool
}

func (c *wireConn) Write(b []byte) (int, error) {
	c.wrote.Store(true)
	return c.Conn.Write(b)
}

func (c *wireConn) Read(b []byte) (int, error) {
	if c.wrote.Swap(false) {
		c.trips.Add(1)
	}
	return c.Conn.Read(b)
}

const spanBackendGone = "a read of Postgres's view found the backend gone while the span was open"

const spanLayout = "2006-01-02T15:04:05.000000Z07:00"

func spanStamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(spanLayout)
}

func (c *watchedConn) connect(pg *pgconn.PgConn) {
	c.pid = pg.PID()
	c.application = pg.ParameterStatus("application_name")
	c.pending.Store(0)
	c.connected.Store(true)
}

func (c *watchedConn) identify(ctx context.Context, pg *pgconn.PgConn) error {
	if c.watch.spansAfter > 0 {
		c.connect(pg)
	}
	read, stop := ctx, func() {}
	if c.own {
		var cancel context.CancelFunc
		read, cancel = context.WithTimeout(ctx, observerReadTimeout)
		defer cancel()
	} else {
		stop = cancelPastBound(ctx, pg)
	}
	results, err := pg.Exec(read, observerIdentity).ReadAll()
	stop()
	micros, err := identityStart(results, err)
	if err != nil && (c.own || pg.IsClosed()) {
		if c.watch.spansAfter > 0 {
			c.lost(read, err)
			if c.own {
				c.retire()
			}
		}
		return fmt.Errorf("read the backend's start as the connection connects: %w", err)
	}
	if err == nil {
		c.mu.Lock()
		c.backendStart = time.UnixMicro(micros)
		c.mu.Unlock()
	}
	return nil
}

func cancelPastBound(ctx context.Context, pg *pgconn.PgConn) (stop func()) {
	bound, cancelBound := context.WithTimeout(ctx, observerReadTimeout)
	sent := make(chan struct{})
	stopRequest := context.AfterFunc(bound, func() {
		defer close(sent)
		request, cancel := context.WithTimeout(ctx, observerReadTimeout)
		defer cancel()
		_ = pg.CancelRequest(request)
	})
	return func() {
		if !stopRequest() {
			<-sent
		}
		cancelBound()
	}
}

func identityStart(results []*pgconn.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		return 0, errors.New("the read answered no single value")
	}
	return strconv.ParseInt(string(results[0].Rows[0][0]), 10, 64)
}

func (c *watchedConn) scheduleSpan() {
	wait := time.Until(c.cand.spanStart.Add(c.watch.spansAfter))
	if c.spanTimer == nil {
		c.spanTimer = time.AfterFunc(wait, c.fireSpan)
	} else {
		c.spanTimer.Reset(wait)
	}
}

func (c *watchedConn) fireSpan() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cand.open || c.cand.spanEnded || c.cand.spanID != "" || time.Since(c.cand.spanStart) < c.watch.spansAfter {
		return
	}
	c.writeSpanOpen()
}

func (c *watchedConn) writeSpanOpen() {
	c.cand.spanID = c.newSpanID()
	c.watch.spans.name(c, c.cand.spanID)
	c.watch.logger().LogAttrs(context.Background(), slog.LevelInfo, longtx.SpanOpenMessage, c.spanAttrs(0)...)
}

func (c *watchedConn) newSpanID() string {
	return c.watch.process + "/" + strconv.FormatUint(uint64(c.pid), 10) + "/" + strconv.FormatUint(c.watch.spanSeq.Add(1), 10)
}

func (c *watchedConn) spanAttrs(more int) []slog.Attr {
	return append(make([]slog.Attr, 0, 9+more),
		slog.String(longtx.ProcessKey, c.watch.process),
		slog.Bool(longtx.ExemptKey, c.cand.exempt),
		slog.String(longtx.SpanKey, c.cand.spanID),
		slog.Int(longtx.PIDKey, int(c.pid)),
		slog.String(longtx.BackendStartKey, spanStamp(c.backendStart)),
		slog.String(longtx.ApplicationKey, c.cand.application),
		slog.String(longtx.SpanStartKey, spanStamp(c.cand.spanStart)),
		slog.Int64(longtx.ThresholdKey, c.watch.spansAfter.Milliseconds()),
		slog.String(longtx.InitiatingPathKey, c.initiatingPath()))
}

func (c *watchedConn) endSpan(at time.Time, end, failure string) {
	if c.watch.spansAfter == 0 || !c.cand.open || c.cand.spanEnded {
		return
	}
	c.cand.spanEnded = true
	c.spanTimer.Stop()
	length := at.Sub(c.cand.spanStart)
	trips := c.trips.Load() - c.cand.tripsAt
	if c.cand.spanID == "" {
		switch {
		case length >= c.watch.spansAfter:
			c.writeSpanOpen()
		case c.watch.spanRoundTrips > 0 && trips >= c.watch.spanRoundTrips:
			c.cand.spanID = c.newSpanID()
		default:
			return
		}
	}
	c.watch.spans.drop(c)
	attrs := append(c.spanAttrs(5), slog.String(longtx.SpanEndKey, spanStamp(at)),
		slog.Int64(longtx.LengthUSKey, length.Microseconds()), slog.String(longtx.EndKey, end),
		slog.Int64(longtx.RoundTripsKey, trips))
	if failure != "" {
		attrs = append(attrs, slog.String(longtx.ErrorKey, failure))
	}
	c.watch.logger().LogAttrs(context.Background(), slog.LevelInfo, longtx.SpanEndMessage, attrs...)
}

func (c *watchedConn) lost(ctx context.Context, err error) {
	if c.watch.spansAfter == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil || err == nil {
		c.endSpan(time.Now(), longtx.SpanClosed, "")
		return
	}
	c.endSpan(time.Now(), longtx.SpanTransportError, err.Error())
}

func (c *watchedConn) failed(err error) {
	if c.watch.spansAfter == 0 || errors.Is(err, os.ErrDeadlineExceeded) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.endSpan(time.Now(), longtx.SpanTransportError, err.Error())
}
