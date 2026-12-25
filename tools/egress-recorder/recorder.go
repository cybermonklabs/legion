package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	sideDispatch = "dispatch"
	sideGitHub   = "github"
	sideOther    = "other"
)

type line struct {
	At     time.Time `json:"at"`
	Side   string    `json:"side"`
	Client string    `json:"client"`
	Method string    `json:"method"`
	Host   string    `json:"host"`
	Path   string    `json:"path"`
	// OmitDiffs is the one word of a query the record keeps: an event feed read without it carries a
	// document's markdown, and the rest of a query can hold an agent's own words.
	OmitDiffs bool `json:"omit_diffs,omitempty"`
	Status    int  `json:"status"`
}

type lineLog struct {
	mu   sync.Mutex
	file *os.File
	now  func() time.Time
}

func openLog(path string) (*lineLog, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &lineLog{file: file, now: time.Now}, nil
}

func (l *lineLog) write(entry line) error {
	entry.At = l.now().UTC()
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err = l.file.Write(append(data, '\n'))
	return err
}

func (l *lineLog) close() error { return l.file.Close() }

type recorder struct {
	dispatch  *url.URL
	lines     *lineLog
	authority *authority
	clients   clients
	direct    http.RoundTripper
	upstream  http.RoundTripper
	dial      func(ctx context.Context, network, address string) (net.Conn, error)
	failed    func(error)
	logs      *log.Logger
}

func newRecorder(dispatch *url.URL, lines *lineLog, authority *authority, clients clients) *recorder {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport := func() *http.Transport {
		return &http.Transport{
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
	}
	return &recorder{
		dispatch:  dispatch,
		lines:     lines,
		authority: authority,
		clients:   clients,
		direct:    transport(),
		upstream:  transport(),
		dial:      dialer.DialContext,
		failed:    func(error) {},
		logs:      log.New(os.Stderr, "egress-recorder: ", log.LstdFlags),
	}
}

type clientKey struct{}

type connClient struct {
	once    sync.Once
	conn    net.Conn
	clients clients
	name    string
}

func (c *connClient) get() string {
	c.once.Do(func() { c.name = c.clients.of(c.conn) })
	return c.name
}

func (r *recorder) server() *http.Server {
	return &http.Server{
		Handler:           r,
		ReadHeaderTimeout: time.Minute,
		ErrorLog:          r.logs,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, clientKey{}, &connClient{conn: conn, clients: r.clients})
		},
	}
}

func (r *recorder) record(entry line) {
	if err := r.lines.write(entry); err != nil {
		r.failed(err)
	}
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	client := clientUnknown
	if held, ok := req.Context().Value(clientKey{}).(*connClient); ok {
		client = held.get()
	}
	switch {
	case req.Method == http.MethodConnect:
		r.connect(w, req, client)
	case req.URL.IsAbs():
		host := hostOf(req.URL.Scheme, req.URL.Host)
		entry := line{Side: sideOf(req.URL.Hostname()), Client: client, Method: req.Method, Host: host, Path: req.URL.EscapedPath(), OmitDiffs: omitsDiffs(req.URL)}
		r.forward(w, req, entry, &url.URL{Scheme: req.URL.Scheme, Host: req.URL.Host}, r.direct)
	default:
		entry := line{Side: sideDispatch, Client: client, Method: req.Method, Host: req.Host, Path: req.URL.EscapedPath(), OmitDiffs: omitsDiffs(req.URL)}
		r.forward(w, req, entry, r.dispatch, r.direct)
	}
}

func (r *recorder) forward(w http.ResponseWriter, req *http.Request, entry line, target *url.URL, transport http.RoundTripper) {
	var once sync.Once
	answered := func(status int) {
		once.Do(func() {
			entry.Status = status
			r.record(entry)
		})
	}
	proxy := &httputil.ReverseProxy{
		Rewrite:       func(out *httputil.ProxyRequest) { out.SetURL(target) },
		Transport:     transport,
		FlushInterval: -1,
		ErrorLog:      r.logs,
		ModifyResponse: func(response *http.Response) error {
			answered(response.StatusCode)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			answered(http.StatusBadGateway)
			r.logs.Printf("%s %s%s: %v", entry.Method, entry.Host, entry.Path, err)
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, req)
}

func (r *recorder) connect(w http.ResponseWriter, req *http.Request, client string) {
	address := req.Host
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host, address = address, net.JoinHostPort(address, "443")
	}
	entry := line{Side: sideOf(host), Client: client, Method: http.MethodConnect, Host: hostOf("https", address)}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		entry.Status = http.StatusInternalServerError
		r.record(entry)
		http.Error(w, "the recorder cannot take over this connection", http.StatusInternalServerError)
		return
	}
	if entry.Side == sideGitHub && client == clientDaemon {
		conn, buffered, err := hijacker.Hijack()
		if err != nil {
			r.logs.Printf("CONNECT %s: %v", address, err)
			return
		}
		r.open(conn, buffered.Reader, host, entry)
		return
	}
	upstream, err := r.dial(context.WithoutCancel(req.Context()), "tcp", address)
	if err != nil {
		entry.Status = http.StatusBadGateway
		r.record(entry)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil {
		_ = upstream.Close()
		r.logs.Printf("CONNECT %s: %v", address, err)
		return
	}
	entry.Status = http.StatusOK
	r.record(entry)
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		_ = conn.Close()
		_ = upstream.Close()
		return
	}
	pipe(&bufferedConn{Conn: conn, reader: buffered.Reader}, upstream)
}

func (r *recorder) open(conn net.Conn, buffered *bufio.Reader, host string, entry line) {
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	session := tls.Server(&bufferedConn{Conn: conn, reader: buffered}, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			return r.authority.leaf(cmp.Or(hello.ServerName, host))
		},
	})
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := session.Handshake(); err != nil {
		r.logs.Printf("CONNECT %s: the client refused the recorder's certificate or ended the handshake: %v", entry.Host, err)
		r.record(entry)
		return
	}
	_ = conn.SetDeadline(time.Time{})
	target := &url.URL{Scheme: "https", Host: entry.Host}
	serveOne(session, r.logs, http.HandlerFunc(func(w http.ResponseWriter, in *http.Request) {
		inner := line{Side: entry.Side, Client: entry.Client, Method: in.Method, Host: entry.Host, Path: in.URL.EscapedPath(), OmitDiffs: omitsDiffs(in.URL)}
		r.forward(w, in, inner, target, r.upstream)
	}))
}

func omitsDiffs(u *url.URL) bool {
	return u.Query().Get("omit_diffs") == "true"
}

func sideOf(host string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "github.com" || strings.HasSuffix(host, ".github.com") {
		return sideGitHub
	}
	return sideOther
}

func hostOf(scheme, address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		return host
	}
	return address
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func pipe(client, upstream net.Conn) {
	defer func() { _ = client.Close() }()
	defer func() { _ = upstream.Close() }()
	done := make(chan struct{}, 2)
	carry := func(to, from net.Conn) {
		_, _ = io.Copy(to, from)
		if half, ok := unwrap(to).(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		} else {
			_ = to.Close()
		}
		done <- struct{}{}
	}
	go carry(upstream, client)
	go carry(client, upstream)
	<-done
	<-done
}

func unwrap(conn net.Conn) net.Conn {
	if buffered, ok := conn.(*bufferedConn); ok {
		return buffered.Conn
	}
	return conn
}

type oneListener struct {
	mu   sync.Mutex
	conn net.Conn
	done chan struct{}
	addr net.Addr
}

func (l *oneListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	conn := l.conn
	l.conn = nil
	l.mu.Unlock()
	if conn != nil {
		return conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *oneListener) Close() error   { return nil }
func (l *oneListener) Addr() net.Addr { return l.addr }

type watchedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *watchedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.closed) })
	return err
}

func serveOne(conn net.Conn, logs *log.Logger, handler http.Handler) {
	closed := make(chan struct{})
	listener := &oneListener{conn: &watchedConn{Conn: conn, closed: closed}, done: closed, addr: conn.LocalAddr()}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Minute, ErrorLog: logs}
	_ = server.Serve(listener)
}
