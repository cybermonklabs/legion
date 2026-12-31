package conflicts

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"
)

const relayAttempts = 3

const (
	relayUnreached  = "merge window: the relay could not open a connection to the origin"
	relayUnanswered = "merge window: the origin left a new connection without an answer"
	relayClosed     = "merge window: the origin closed a new connection without an answer"
)

type relaySettings struct {
	helloBound, connectBound, answerBound time.Duration
	dial                                  func(ctx context.Context, network, address string) (net.Conn, error)
	log                                   *slog.Logger
}

type relay struct {
	relaySettings
	url, origin string
	listener    net.Listener
	server      *http.Server
	ended       context.Context
	end         context.CancelFunc
	stopped     chan error
}

// ReachOriginThroughRelay makes the git of a handler that NewHandler, NewUnchangedHandler or
// NewDiskGuardedHandler made reach its origin through a relay on loopback, where that origin is
// https. GitHub leaves a small share of new connections without an answer. git has no bound for one,
// and its low-speed bound counts only once a transfer runs, so such a git command waits for up to
// curl's 300 seconds. The relay gives a connection up where the name lookup and the connection take
// more than 5 seconds, or where the origin sends no byte within 5 seconds of the client's TLS hello,
// and sends the hello again on a new connection, on three connections in all: so git waits at most
// 30 seconds for its answer or an error. Each connection it gives up logs one line by what happened:
// relayUnreached, relayUnanswered or relayClosed. It opens no further connection once its client has
// gone, and ends a client that sends no hello within 5 seconds. After the origin's first byte it only
// copies: the TLS session is git's own with the origin, so the relay reads no request and no token.
// A request that names a proxy of its own keeps that one.
//
// stop ends the relay and every connection through it. stopped receives the error with which the
// relay's server ended before stop: every fetch fails after that. For an origin that is not https
// the function starts nothing, and stopped is nil. It refuses an origin that does not parse.
func ReachOriginThroughRelay(h http.Handler) (stop func() error, stopped <-chan error, err error) {
	return reachOriginThroughRelay(h, relaySettings{helloBound: 5 * time.Second, connectBound: 5 * time.Second, answerBound: 5 * time.Second,
		dial: new(net.Dialer).DialContext, log: slog.Default()})
}

func reachOriginThroughRelay(h http.Handler, s relaySettings) (func() error, <-chan error, error) {
	wh, ok := h.(*handler)
	if !ok {
		return nil, nil, fmt.Errorf("%T is not a handler NewHandler, NewUnchangedHandler or NewDiskGuardedHandler made", h)
	}
	origin, err := url.Parse(wh.origin)
	if err != nil {
		return nil, nil, fmt.Errorf("the origin does not parse: %w", err)
	}
	if origin.Scheme != "https" {
		return func() error { return nil }, nil, nil
	}
	r, err := startRelay(origin, s)
	if err != nil {
		return nil, nil, err
	}
	wh.relay = r.url
	return r.close, r.stopped, nil
}

func startRelay(origin *url.URL, s relaySettings) (*relay, error) {
	host := origin.Hostname()
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.String() != host {
		return nil, fmt.Errorf("a relay needs an https origin whose host is written as curl writes it, not %q", origin.String())
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start the relay to %s: %w", origin.String(), err)
	}
	ended, end := context.WithCancel(context.Background())
	r := &relay{relaySettings: s, url: "http://" + listener.Addr().String(), origin: net.JoinHostPort(host, cmp.Or(origin.Port(), "443")),
		listener: listener, ended: ended, end: end, stopped: make(chan error, 1)}
	r.server = &http.Server{Handler: r, ReadHeaderTimeout: s.helloBound}
	go func() {
		if err := r.server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			r.stopped <- fmt.Errorf("the relay to the origin %s stopped: %w", r.origin, err)
		}
	}()
	return r, nil
}

func (r *relay) close() error {
	r.end()
	return r.server.Close()
}

func (r *relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodConnect || req.Host != r.origin {
		http.Error(w, "this relay connects to "+r.origin+" alone", http.StatusForbidden)
		return
	}
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer client.Close()
	unwatch := context.AfterFunc(r.ended, func() { _ = client.Close() })
	defer unwatch()
	if err := client.SetDeadline(time.Now().Add(r.helloBound)); err != nil {
		return
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	hello, err := readClientHello(buffered)
	if err != nil {
		r.log.Warn("merge window: the relay read no TLS hello from its client", "error", err)
		return
	}
	if err := client.SetDeadline(time.Time{}); err != nil {
		return
	}
	origin, answer, err := r.connectWhileClientWaits(client, buffered.Reader, hello)
	if err != nil {
		return
	}
	defer context.AfterFunc(r.ended, func() { _ = origin.Close() })()
	defer origin.Close()
	if _, err := client.Write(answer); err != nil {
		return
	}
	ended := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(origin, buffered); ended <- struct{}{} }()
	go func() { _, _ = io.Copy(client, origin); ended <- struct{}{} }()
	<-ended
}

func readClientHello(from io.Reader) ([]byte, error) {
	const recordHeader, messageHeader, handshake, most = 5, 4, 22, 64 << 10
	var records, message []byte
	for size := messageHeader; len(message) < size; {
		header := make([]byte, recordHeader)
		if _, err := io.ReadFull(from, header); err != nil {
			return nil, err
		}
		body := make([]byte, binary.BigEndian.Uint16(header[3:]))
		if header[0] != handshake || len(records)+len(body) > most {
			return nil, errors.New("the client's first message is no TLS hello")
		}
		if _, err := io.ReadFull(from, body); err != nil {
			return nil, err
		}
		records = append(append(records, header...), body...)
		if message = append(message, body...); len(message) >= messageHeader {
			size = messageHeader + int(binary.BigEndian.Uint32(message)&(1<<24-1))
		}
	}
	return records, nil
}

func (r *relay) connectWhileClientWaits(client net.Conn, from *bufio.Reader, hello []byte) (net.Conn, []byte, error) {
	ctx, gone := context.WithCancel(r.ended)
	defer gone()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		if _, err := from.Peek(1); err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			gone()
		}
	}()
	origin, answer, err := r.connect(ctx, hello)
	_ = client.SetReadDeadline(time.Unix(1, 0))
	<-watched
	_ = client.SetReadDeadline(time.Time{})
	return origin, answer, err
}

func (r *relay) connect(ctx context.Context, hello []byte) (net.Conn, []byte, error) {
	var err error
	for attempt := 1; attempt <= relayAttempts && ctx.Err() == nil; attempt++ {
		started := time.Now()
		origin, answer, gaveUp, openErr := r.open(ctx, hello)
		if openErr == nil {
			return origin, answer, nil
		}
		if err = openErr; ctx.Err() == nil {
			r.log.Warn(gaveUp, "origin", r.origin, "attempt", attempt, "of", relayAttempts, "seconds", time.Since(started).Seconds(), "error", err)
		}
	}
	return nil, nil, cmp.Or(context.Cause(ctx), err)
}

func (r *relay) open(ctx context.Context, hello []byte) (net.Conn, []byte, string, error) {
	dialing, cancel := context.WithTimeout(ctx, r.connectBound)
	defer cancel()
	origin, err := r.dial(dialing, "tcp", r.origin)
	if err != nil {
		_, lookup := errors.AsType[*net.DNSError](err)
		if !lookup && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)) {
			return nil, nil, relayUnanswered, err
		}
		return nil, nil, relayUnreached, err
	}
	interrupt := context.AfterFunc(ctx, func() { _ = origin.Close() })
	answer, err := firstAnswer(origin, hello, r.answerBound)
	if !interrupt() && err == nil {
		err = context.Cause(ctx)
	}
	if err != nil {
		_ = origin.Close()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil, nil, relayUnanswered, err
		}
		return nil, nil, relayClosed, err
	}
	return origin, answer, "", nil
}

func firstAnswer(origin net.Conn, hello []byte, bound time.Duration) ([]byte, error) {
	if err := origin.SetDeadline(time.Now().Add(bound)); err != nil {
		return nil, err
	}
	if _, err := origin.Write(hello); err != nil {
		return nil, err
	}
	if err := origin.SetReadDeadline(time.Now().Add(bound)); err != nil {
		return nil, err
	}
	answer := make([]byte, 16<<10)
	n, err := origin.Read(answer)
	if n == 0 {
		return nil, err
	}
	return answer[:n], origin.SetDeadline(time.Time{})
}
