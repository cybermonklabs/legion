package githubapp

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// meterScopeKey carries, on a GraphQL request's context, the scope its token is held under (send),
// which the meter keys the request by; a REST request's call carries its own (restCall.scope).
type meterScopeKey struct{}

// flightKey carries an admitted request's flight to the dial of its connection.
type flightKey struct{}

// meterTransport is the wire of a client with a CI repair meter (WithRepairMeter): it refuses a
// request to another origin than the API's and one whose credential names neither the App nor an
// installation, counts every other request on the meter, and sends each one it admitted on a
// connection of its own, dialed for it, whose bytes must all be written before the admission's
// write deadline (RepairMeter.writeWindow). A request is never sent again: a connection GitHub
// closes unanswered is that request's failure.
type meterTransport struct {
	client *Client
	meter  *RepairMeter
	wire   *http.Transport
}

func newMeterTransport(c *Client, m *RepairMeter) *meterTransport {
	t := &meterTransport{client: c, meter: m}
	t.wire = &http.Transport{
		Proxy:               nil,
		DialContext:         t.dial,
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSNextProto:        map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
	return t
}

func (t *meterTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if !t.client.isAPIOrigin(req.URL) {
		closeRequestBody(req)
		return nil, t.meter.refuse(ctx, githubreads.PassKey, githubreads.ReasonOffOrigin)
	}
	key, ok := t.client.meterKey(req)
	if !ok {
		closeRequestBody(req)
		return nil, t.meter.refuse(ctx, githubreads.PassKey, githubreads.ReasonUnknownCredential)
	}
	admission, err := t.meter.admit(ctx, key)
	if err != nil {
		closeRequestBody(req)
		return nil, err
	}
	githubreads.NoteSent(ctx)
	t.meter.note(key, func(s *RepairKeyStats) {
		if req.Response != nil {
			s.RedirectHops++
		}
		if key == githubreads.AppKey && req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/access_tokens") {
			s.Mints++
		}
	})
	flight := &repairFlight{admission: admission}
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Reused {
				t.meter.note(key, func(s *RepairKeyStats) { s.ReusedConnections++ })
			}
		},
		WroteRequest: func(httptrace.WroteRequestInfo) {
			wait := time.Since(admission.admitted)
			t.meter.note(key, func(s *RepairKeyStats) { s.WriteWaitMax = max(s.WriteWaitMax, wait) })
		},
	}
	sent := req.WithContext(httptrace.WithClientTrace(context.WithValue(ctx, flightKey{}, flight), trace))
	began := time.Now()
	response, err := t.wire.RoundTrip(sent)
	took := time.Since(began)
	t.meter.mu.Lock()
	t.meter.stats.requestTimes = append(t.meter.stats.requestTimes, took)
	t.meter.mu.Unlock()
	if err != nil {
		flight.close()
	}
	return response, err
}

func closeRequestBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// meterKey is the key the meter counts req under: 0 for a request the App's JWT signs, the
// installation's id for one its token makes, and false where req's scope names neither.
func (c *Client) meterKey(req *http.Request) (int64, bool) {
	var scope string
	if call, _ := req.Context().Value(restCallKey{}).(*restCall); call != nil {
		scope = call.scope
	} else if held, ok := req.Context().Value(meterScopeKey{}).(string); ok {
		scope = held
	} else {
		return githubreads.PassKey, false
	}
	return c.scopeKey(scope)
}

// scopeKey is the register's key of scope: githubreads.AppKey for the App's scope, an
// installation's id for its scope, and githubreads.PassKey, false, for any other.
func (c *Client) scopeKey(scope string) (int64, bool) {
	if scope != "" && scope == c.appScope {
		return githubreads.AppKey, true
	}
	if id, ok := strings.CutPrefix(scope, installationScopePrefix); ok {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
			return n, true
		}
	}
	return githubreads.PassKey, false
}

// repairFlight is one admitted request's time on the wire: its connection may write only before
// the admission's deadline, and once closed writes nothing.
type repairFlight struct {
	admission repairAdmission
	mu        sync.Mutex
	closed    bool
}

// open reports whether the flight may still write at now, and closes it where it may not.
func (f *repairFlight) open(now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed && now.After(f.admission.deadline) {
		f.closed = true
	}
	return !f.closed
}

func (f *repairFlight) close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}

// dial dials the connection of the admitted request whose flight ctx carries, and of no other: a
// dial with no flight, or past the flight's write deadline, dials nothing. The connection closes
// with a reset rather than a lingering close (linger 0), and writes only inside the flight.
func (t *meterTransport) dial(ctx context.Context, network, address string) (net.Conn, error) {
	flight, _ := ctx.Value(flightKey{}).(*repairFlight)
	if flight == nil {
		return nil, errFlightClosed
	}
	if t.meter.hooks.beforeDial != nil {
		t.meter.hooks.beforeDial(ctx)
	}
	if !flight.open(time.Now()) {
		return nil, errFlightClosed
	}
	dialer := net.Dialer{Deadline: flight.admission.deadline}
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		flight.close()
		return nil, err
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		setLinger := t.meter.hooks.setLinger
		if setLinger == nil {
			setLinger = func(conn *net.TCPConn) error { return conn.SetLinger(0) }
		}
		if err := setLinger(tcp); err != nil {
			_ = conn.Close()
			flight.close()
			return nil, fmt.Errorf("set the CI repair connection's linger to 0: %w", err)
		}
	}
	return &flightConn{Conn: conn, flight: flight}, nil
}

// flightConn is an admitted request's connection: each write first checks the flight is open and
// bounds the write by the flight's deadline, and a write that cannot be bounded is not made.
type flightConn struct {
	net.Conn
	flight *repairFlight
}

func (c *flightConn) Write(p []byte) (int, error) {
	if !c.flight.open(time.Now()) {
		return 0, errFlightClosed
	}
	if err := c.Conn.SetWriteDeadline(c.flight.admission.deadline); err != nil {
		c.flight.close()
		return 0, fmt.Errorf("bound the CI repair connection's write: %w", err)
	}
	return c.Conn.Write(p)
}
