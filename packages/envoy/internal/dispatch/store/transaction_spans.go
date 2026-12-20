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

// A candidate's span, while the span threshold is set (WithTransactionSpansAfter), runs from its
// epoch as it opened, the start of the traced call that opened it or else the first write that
// could open a transaction, to its end: the ReadyForQuery that says no transaction is open and
// answers the client's last message, which Postgres sends only once the commit has ended and its
// locks are released; the client's Terminate or close; or a failure of the connection. A span still
// open at the threshold writes its open record (longtx.SpanOpenMessage), by a timer of its own, and
// its end then writes its end record (longtx.SpanEndMessage), which names the round trips its
// connection made on the wire while it was open (wireConn). A span under the threshold writes
// nothing, unless the span round-trip threshold is set (WithTransactionSpansRoundTripsAfter) and
// its round trips reach it: then it writes its end record alone. Every candidate has one, an exempt
// one (withoutTransactionWatch) and the observer's own among them.

// wireConn is a connection's dialed net.Conn, under any TLS, while the span threshold is set. It
// counts the connection's round trips on the wire into trips (watchedConn.trips): one at the
// first read after a write. The reads of one answer count once, and a read that no write came
// before, such as a notification's, counts nothing.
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

// spanBackendGone is the error of a span's end record where a read of the observer found the span's
// backend gone before the client saw its connection end.
const spanBackendGone = "a read of Postgres's view found the backend gone while the span was open"

// spanLayout is RFC 3339 to the microsecond, in which a span record writes each time, in UTC.
const spanLayout = "2006-01-02T15:04:05.000000Z07:00"

// spanStamp is t as a span record writes it, empty for the zero time.
func spanStamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(spanLayout)
}

// connect marks the connection connected: its backend's pid and application_name, and the watch
// following its protocol from the next message on. identify does it as the connection connects
// while the span threshold is set, so the read it sends is a candidate, and TraceConnectEnd does it
// otherwise.
func (c *watchedConn) connect(pg *pgconn.PgConn) {
	c.pid = pg.PID()
	c.application = pg.ParameterStatus("application_name")
	c.pending.Store(0)
	c.connected.Store(true)
}

// identify reads the backend start of pg as it connects (observerIdentity): on the observer's own
// connection, so a read on a replacement connection can tell whether that backend is gone (retire),
// and, while the span threshold is set, on every connection, so a span record names its backend's
// start. With the threshold set it marks the connection connected first, so the read is a candidate
// as any statement is and its span writes its records; without it TraceConnectEnd has not yet
// marked the connection connected, and the read opens no candidate.
//
// The observer's own connection reads within observerReadTimeout and fails to connect where it
// cannot read: a backend of no known start could not be told apart from a later one that takes its
// pid. pgx then closes it with no Terminate, the read's span ends as a call's that left its
// connection closed (lost), and the connection retires. Any other connection only names its
// backend's start in its span records, which a reader can also tie by pid and the server's login
// line, so a read that runs past observerReadTimeout or fails leaves it serving with no backend
// start (cancelPastBound), unless the read left it closed. The read stays in identify itself, so
// the read's initiating_path starts there.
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

// cancelPastBound sends a cancel request for what pg runs (pgconn's CancelRequest) once
// observerReadTimeout has passed: the server then ends a statement still running with its 57014
// answer and the connection still serves, where a deadline on ctx would have pgx close it. A
// statement the server has already answered keeps its answer. The stop it returns waits for a
// cancel request already begun to be sent, so the cancel can reach no later statement.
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

// identityStart is the backend start, in microseconds since the Unix epoch, that a read of
// observerIdentity answered with results, or that read's err.
func identityStart(results []*pgconn.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		return 0, errors.New("the read answered no single value")
	}
	return strconv.ParseInt(string(results[0].Rows[0][0]), 10, 64)
}

// scheduleSpan arms the span timer for the moment the candidate's span reaches the threshold. The
// caller holds mu.
func (c *watchedConn) scheduleSpan() {
	wait := time.Until(c.cand.spanStart.Add(c.watch.spansAfter))
	if c.spanTimer == nil {
		c.spanTimer = time.AfterFunc(wait, c.fireSpan)
	} else {
		c.spanTimer.Reset(wait)
	}
}

// fireSpan is the span timer: the candidate's span, still open, has reached the threshold.
func (c *watchedConn) fireSpan() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cand.open || c.cand.spanEnded || c.cand.spanID != "" || time.Since(c.cand.spanStart) < c.watch.spansAfter {
		return
	}
	c.writeSpanOpen()
}

// writeSpanOpen gives the candidate's span its id and writes its open record. The caller holds mu.
func (c *watchedConn) writeSpanOpen() {
	c.cand.spanID = c.newSpanID()
	c.watch.spans.name(c, c.cand.spanID)
	c.watch.logger().LogAttrs(context.Background(), slog.LevelInfo, longtx.SpanOpenMessage, c.spanAttrs(0)...)
}

// newSpanID is the next span id of the candidate's connection: "<process>/<pid>/<seq>".
func (c *watchedConn) newSpanID() string {
	return c.watch.process + "/" + strconv.FormatUint(uint64(c.pid), 10) + "/" + strconv.FormatUint(c.watch.spanSeq.Add(1), 10)
}

// spanAttrs is what each record of the candidate's span carries, with room for more after it. The
// caller holds mu.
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

// endSpan ends the candidate's span at at, by end, with failure where end is
// longtx.SpanTransportError: a span that wrote its open record writes its end record, and one at
// the threshold whose timer has not yet written its open record writes both. One under the
// threshold writes its end record alone where its round trips reach the span round-trip threshold,
// and nothing otherwise. A span ends once. The caller holds mu.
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

// lost ends the candidate's span where a call, on ctx with err, left its connection closed with no
// Terminate the writer saw: closed where ctx had ended, since pgx then closes the connection for
// its caller, or where the call answered no error; otherwise transport_error with err, as where
// the server ended the session with a FATAL answer, after which pgx closes the connection.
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

// failed is err ending the connection under the client, which ends the candidate's span in
// transport_error: a read or a write of the connection that failed, or an error answer after which
// pgconn closes it (install). The deadline pgx sets on the connection where a call's context ends
// (pgconn's DeadlineContextWatcherHandler) is no such end: that is the client giving the call up,
// and the Terminate pgx then writes, or the call's end (lost), ends the span closed.
func (c *watchedConn) failed(err error) {
	if c.watch.spansAfter == 0 || errors.Is(err, os.ErrDeadlineExceeded) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.endSpan(time.Now(), longtx.SpanTransportError, err.Error())
}
