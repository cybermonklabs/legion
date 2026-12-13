package envoyload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// answerHop is lost_publish_answer's cut on a sender's real path to its listener: an HTTP hop on
// 127.0.0.1 that forwards each request whole to the listener and waits for the listener's whole
// answer, then discards that answer and closes the sender's connection without writing a byte. The
// listener has answered, and the sender gets no answer: a transport error, never a status. The
// forwarded request runs on a context detached from the sender's, bounded by bound alone, so a
// sender that gives up never cancels a request the listener is still answering.
type answerHop struct {
	target   *url.URL
	bound    time.Duration
	client   *http.Client
	listener net.Listener
	server   *http.Server
	served   chan struct{}
	mu       sync.Mutex
	answers  []HopAnswer
}

// HopAnswer is one request the hop forwarded and the listener's answer to it, which the sender
// never got: the request's method and path, when the hop began to forward it, the listener's
// status and the size of its answer's body (0 and no answered_at where no answer came, with the
// error), and when the hop cut the sender's connection.
type HopAnswer struct {
	Method      string     `json:"method"`
	Path        string     `json:"path"`
	ForwardedAt time.Time  `json:"forwarded_at"`
	Status      int        `json:"status"`
	AnswerBytes int        `json:"answer_bytes"`
	AnsweredAt  *time.Time `json:"answered_at"`
	Error       string     `json:"error"`
	CutAt       time.Time  `json:"cut_at"`
}

// hopByHopHeaders are the headers that name one connection, which the hop does not copy onto the
// forwarded request (RFC 9110, section 7.6.1).
var hopByHopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// newAnswerHop serves the hop to target on 127.0.0.1:0 until Close. Each forwarded request waits
// at most bound for the listener's answer.
func newAnswerHop(target *url.URL, bound time.Duration) (*answerHop, error) {
	if target == nil || target.Scheme == "" || target.Host == "" {
		return nil, fmt.Errorf("answer hop: no target listener URL: %v", target)
	}
	if bound <= 0 {
		return nil, errors.New("answer hop: the forwarded request's bound must be above 0")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("answer hop: %w", err)
	}
	h := &answerHop{
		target: target, bound: bound, listener: listener, served: make(chan struct{}),
		// The hop's own transport: no other server's Close reaches its connections, and a
		// redirect is the listener's answer, never followed.
		client: &http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	h.server = &http.Server{Handler: h, ReadHeaderTimeout: bound}
	go func() {
		defer close(h.served)
		_ = h.server.Serve(listener)
	}()
	return h, nil
}

// URL is the hop's base URL, which a sender's listener client takes in place of its listener's.
func (h *answerHop) URL() string {
	return "http://" + h.listener.Addr().String()
}

// Answers is each request the hop forwarded so far, in the order its answer came.
func (h *answerHop) Answers() []HopAnswer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.answers)
}

// Close stops the hop: it takes no new request, and waits for each request it is forwarding to
// take its listener's answer and cut its sender, at most the forward's bound and a second. A
// request still forwarding then is cut off with its connection.
func (h *answerHop) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), h.bound+time.Second)
	defer cancel()
	err := h.server.Shutdown(ctx)
	if err != nil {
		err = errors.Join(err, h.server.Close())
	}
	<-h.served
	h.client.CloseIdleConnections()
	return err
}

// ServeHTTP forwards r whole (method, path, query, headers with Authorization, the whole body) to
// the target, reads the listener's whole answer, records it, and then cuts the sender's connection
// without writing. The record is kept before the cut, so Close, which waits until the connection
// is cut, finds it.
func (h *answerHop) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := HopAnswer{Method: r.Method, Path: r.URL.RequestURI()}
	body, err := io.ReadAll(r.Body)
	answer.ForwardedAt = time.Now().UTC()
	if err != nil {
		answer.Error = fmt.Sprintf("read the sender's request: %v", err)
		h.keep(answer)
		cutSender(w)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), h.bound)
	defer cancel()
	forward := *h.target
	forward.Path = strings.TrimSuffix(h.target.Path, "/") + r.URL.Path
	forward.RawPath, forward.RawQuery = "", r.URL.RawQuery
	request, err := http.NewRequestWithContext(ctx, r.Method, forward.String(), bytes.NewReader(body))
	if err != nil {
		answer.Error = fmt.Sprintf("forward the request: %v", err)
		h.keep(answer)
		cutSender(w)
		return
	}
	request.Header = r.Header.Clone()
	for _, name := range hopByHopHeaders {
		request.Header.Del(name)
	}
	response, err := h.client.Do(request)
	if err != nil {
		answer.Error = fmt.Sprintf("forward the request: %v", err)
	} else {
		read, readErr := io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		at := time.Now().UTC()
		answer.Status, answer.AnswerBytes, answer.AnsweredAt = response.StatusCode, int(read), &at
		if readErr != nil {
			answer.Error = fmt.Sprintf("read the listener's answer: %v", readErr)
		}
	}
	h.keep(answer)
	cutSender(w)
}

// keep records answer, stamped with the time of the cut that follows it.
func (h *answerHop) keep(answer HopAnswer) {
	answer.CutAt = time.Now().UTC()
	h.mu.Lock()
	h.answers = append(h.answers, answer)
	h.mu.Unlock()
}

// cutSender closes the sender's connection without writing a byte of an answer: it takes the
// connection from the server and closes it, or, where the server cannot hand it over, aborts the
// handler, which closes the connection as well.
func cutSender(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}
