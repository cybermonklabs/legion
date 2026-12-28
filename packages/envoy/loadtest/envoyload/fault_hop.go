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
// error), and when the hop turned to cut the sender's connection, just before the cut.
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

const publishRoute = "/v1/messages/publish"

func (a *HopAnswer) wholeAnswerOf(route string, returned time.Time) bool {
	return a != nil && a.Path == route && a.Status != 0 && a.AnsweredAt != nil && a.Error == "" &&
		!a.CutAt.Before(*a.AnsweredAt) && !returned.Before(a.CutAt)
}

var hopByHopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

const answerHopCloseGrace = time.Second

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
		client: &http.Client{Transport: tracedTransport{pooledTransport()}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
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
	ctx, cancel := context.WithTimeout(context.Background(), h.bound+answerHopCloseGrace)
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

func (h *answerHop) keep(answer HopAnswer) {
	answer.CutAt = time.Now().UTC()
	h.mu.Lock()
	h.answers = append(h.answers, answer)
	h.mu.Unlock()
}

func cutSender(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}
