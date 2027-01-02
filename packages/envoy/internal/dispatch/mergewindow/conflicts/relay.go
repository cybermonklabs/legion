package conflicts

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"
)

const (
	relayAnswerBound = 5 * time.Second
	relayAttempts    = 3
)

// Relay is a loopback proxy that git reaches its https origin through. GitHub leaves a small share
// of new connections without an answer. git has no bound for one, and its low-speed bound counts
// only once a transfer runs, so such a git command waits for up to curl's 300 seconds. The relay
// ends a connection on which the origin sends no byte within its bound, and sends the client's
// first message on a new one, up to three connections in all. After the origin's first byte it only
// copies: the TLS session is git's own with the origin, so the relay reads no request and no token.
type Relay struct {
	URL string

	origin string
	bound  time.Duration
	server *http.Server
}

// StartRelay serves a relay to origin, an https URL, until Close.
func StartRelay(origin string) (*Relay, error) { return startRelay(origin, relayAnswerBound) }

func startRelay(origin string, bound time.Duration) (*Relay, error) {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return nil, fmt.Errorf("a relay needs an https origin, not %q", origin)
	}
	port := parsed.Port()
	if port == "" {
		port = "443"
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start the relay to %s: %w", origin, err)
	}
	r := &Relay{URL: "http://" + listener.Addr().String(), origin: net.JoinHostPort(parsed.Hostname(), port), bound: bound}
	r.server = &http.Server{Handler: r, ReadHeaderTimeout: relayAnswerBound}
	go func() {
		if err := r.server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("merge window: the relay to the origin stopped", "origin", r.origin, "error", err)
		}
	}()
	return r, nil
}

// Close stops new connections. One that the relay already copies ends with its git command.
func (r *Relay) Close() error { return r.server.Close() }

func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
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
	if err := client.SetDeadline(time.Time{}); err != nil {
		return
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	hello, err := readClientHello(buffered)
	if err != nil {
		slog.Warn("merge window: the relay read no TLS hello from its client", "error", err)
		return
	}
	origin, answer, err := r.connect(hello)
	if err != nil {
		return
	}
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

func (r *Relay) connect(hello []byte) (origin net.Conn, answer []byte, err error) {
	for attempt := 1; attempt <= relayAttempts; attempt++ {
		started := time.Now()
		if origin, answer, err = r.open(hello); err == nil {
			return origin, answer, nil
		}
		slog.Warn("merge window: the origin left a new connection without an answer", "origin", r.origin,
			"attempt", attempt, "of", relayAttempts, "seconds", time.Since(started).Seconds(), "error", err)
	}
	return nil, nil, err
}

func (r *Relay) open(hello []byte) (net.Conn, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.bound)
	defer cancel()
	origin, err := new(net.Dialer).DialContext(ctx, "tcp", r.origin)
	if err != nil {
		return nil, nil, err
	}
	answer, err := firstAnswer(ctx, origin, hello)
	if err != nil {
		return nil, nil, errors.Join(err, origin.Close())
	}
	return origin, answer, nil
}

func firstAnswer(ctx context.Context, origin net.Conn, hello []byte) ([]byte, error) {
	deadline, _ := ctx.Deadline()
	if err := origin.SetDeadline(deadline); err != nil {
		return nil, err
	}
	if _, err := origin.Write(hello); err != nil {
		return nil, err
	}
	answer := make([]byte, 16<<10)
	n, err := origin.Read(answer)
	if n == 0 {
		return nil, err
	}
	return answer[:n], origin.SetDeadline(time.Time{})
}
