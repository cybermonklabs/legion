// Command faultproxy is the HTTP proxy that injects the download fault this repository's retries
// answer. The tool fallback carriers (.github/scripts/tool-fallback-carrier.sh) and the
// proof-sdk-offline proof (.github/ci/jobs/proof-sdk-offline.test.sh) start it.
//
// Invocation:
//
//	faultproxy --mode fail --hosts github.com,get.helm.sh [--bind 127.0.0.1] [--port 0] [--port-file /path/to/fault.port]
//
// It serves both forms a tool fetch reaches a proxy in: CONNECT for HTTPS, and a request with an
// absolute http:// URI for plain HTTP. With --mode fail, the only mode, it answers 504 itself to
// every request for a host that --hosts names, or for a subdomain of one, compared without case,
// before it opens any connection upstream. An empty --hosts faults every host. It passes on a
// request for any other host, so a step can fault the host under test and still reach the rest of
// the network: a CONNECT becomes a tunnel, with the bytes that arrived behind the request head
// sent upstream first, and a plain request goes through net/http/httputil's ReverseProxy. When it
// cannot connect to a passed host (no such host, refused, or no answer in 30 seconds), it answers
// 502.
//
// It answers 400 to a request net/http cannot parse, to a CONNECT that names no host, and to any
// other method whose target is not an absolute http:// URI, and 431 to a request head over 64
// KiB. A client has 300 seconds to send its request head, and a kept-alive client connection idle
// for 60 seconds is closed. A plain request's upstream has 60 seconds to begin its answer before
// the answer is a 502. A tunnel lasts until either side closes it.
//
// Its log is its stderr, one line an event, each beginning `ci-fault-proxy: `. The first line names
// the mode, the listen address, the faulted hosts (`every host` for an empty --hosts) and its PID:
//
//	ci-fault-proxy: mode=fail bind=127.0.0.1 port=40123 hosts=github.com,get.helm.sh pid=4242
//
// Each request it proxies then leaves one line, written before its answer, so the line is in the
// log by the time the client reads the answer. The line names the status it answered, or `pass`
// once its connection upstream opened, the method and the target:
//
//	ci-fault-proxy: 504 CONNECT github.com:443
//	ci-fault-proxy: 502 GET http://127.0.0.1:1/x: dial tcp 127.0.0.1:1: connect: connection refused
//	ci-fault-proxy: pass CONNECT ghcr.io:443
//	ci-fault-proxy: pass GET http://127.0.0.1:4567/github/x
//
// A request answered 400 or 431 leaves no line. Other lines (an error of net/http, say) put a word
// where the status goes, so a reader that takes a numeric status or `pass` skips them.
//
// --port 0 takes a free port from the kernel. --port-file receives the port and a newline, written
// whole by rename after the first log line and once the listener accepts connections, so a reader
// that polls for the file never reads half a number. --bind is the address it listens on,
// 127.0.0.1 by default.
//
// The process is the server itself, so a launcher that starts it as a direct background command
// records its PID. SIGTERM or SIGINT closes the listener and every connection at once and exits 0.
// It makes no request of its own: it sends upstream only what a client asked for.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	headLimit     = 64 << 10
	headTimeout   = 300 * time.Second
	idleTimeout   = 60 * time.Second
	dialTimeout   = 30 * time.Second
	answerTimeout = 60 * time.Second
)

func main() {
	mode := flag.String("mode", "", "the fault; fail, the only mode, answers 504 for each faulted host")
	hosts := flag.String("hosts", "", "comma-separated hosts to fault, each with its subdomains; empty faults every host")
	bind := flag.String("bind", "127.0.0.1", "the address to listen on")
	port := flag.Int("port", 0, "the port to listen on; 0 takes a free port from the kernel")
	portFile := flag.String("port-file", "", "the file the port is written to, whole, once it listens")
	flag.Parse()
	if *mode != "fail" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "faultproxy: --mode fail is required, and no positional argument is taken")
		flag.Usage()
		os.Exit(2)
	}
	logger := log.New(os.Stderr, "ci-fault-proxy: ", 0)
	if err := serve(logger, *hosts, *bind, *port, *portFile); err != nil {
		logger.Print(err)
		os.Exit(1)
	}
}

func serve(logger *log.Logger, hostList, bind string, port int, portFile string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	var hosts []string
	for _, host := range strings.Split(hostList, ",") {
		if host = strings.TrimSpace(host); host != "" {
			hosts = append(hosts, host)
		}
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(bind, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	defer listener.Close()
	port = listener.Addr().(*net.TCPAddr).Port
	server := &http.Server{
		Handler:           newProxy(logger, hosts),
		ReadHeaderTimeout: headTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    headLimit,
		ErrorLog:          logger,
		// `OPTIONS *` reaches the handler, which refuses it as a target that is no absolute URI.
		DisableGeneralOptionsHandler: true,
	}
	named := strings.Join(hosts, ",")
	if named == "" {
		named = "every host"
	}
	logger.Printf("mode=fail bind=%s port=%d hosts=%s pid=%d", bind, port, named, os.Getpid())
	if portFile != "" {
		temporary := fmt.Sprintf("%s.%d.tmp", portFile, os.Getpid())
		if err := os.WriteFile(temporary, []byte(strconv.Itoa(port)+"\n"), 0o666); err != nil {
			return err
		}
		if err := os.Rename(temporary, portFile); err != nil {
			return err
		}
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
		// Close, not Shutdown: the job's end waits for this PID to exit, and a passed request
		// still running has nothing to finish for a job that is over.
		return server.Close()
	}
}

// targetKey carries a plain request's log target to the dial that opens its upstream connection.
type targetKey struct{}

type proxy struct {
	log     *log.Logger
	hosts   []string // lower case
	dialer  net.Dialer
	forward *httputil.ReverseProxy
}

func newProxy(logger *log.Logger, hosts []string) *proxy {
	p := &proxy{log: logger, dialer: net.Dialer{Timeout: dialTimeout}}
	for _, host := range hosts {
		p.hosts = append(p.hosts, strings.ToLower(host))
	}
	p.forward = &httputil.ReverseProxy{
		// The request's absolute URI already names its upstream.
		Rewrite: func(*httputil.ProxyRequest) {},
		// The Transport's Proxy is nil: the http_proxy of a step this process serves names this
		// process. One connection a request, so each request dials, and logs, once.
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				return p.dial(ctx, network, address, ctx.Value(targetKey{}).(string))
			},
			DisableKeepAlives:     true,
			DisableCompression:    true,
			ResponseHeaderTimeout: answerTimeout,
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			answer(w, http.StatusBadGateway, err.Error())
		},
		ErrorLog: logger,
	}
	return p
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		answer(w, http.StatusBadRequest, "an absolute http:// URI is required")
		return
	}
	target := r.Method + " http://" + r.URL.Host + r.URL.RequestURI()
	if p.refused(w, r.URL.Hostname(), target) {
		return
	}
	p.forward.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), targetKey{}, target)))
}

func (p *proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	host, port := r.URL.Hostname(), r.URL.Port()
	if host == "" {
		answer(w, http.StatusBadRequest, "CONNECT takes host:port")
		return
	}
	if port == "" {
		port = "443"
	}
	target := "CONNECT " + host + ":" + port
	if p.refused(w, host, target) {
		return
	}
	upstream, err := p.dial(r.Context(), "tcp", net.JoinHostPort(host, port), target)
	if err != nil {
		answer(w, http.StatusBadGateway, err.Error())
		return
	}
	defer upstream.Close()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		p.log.Printf("hijack %s: %v", target, err)
		return
	}
	defer client.Close()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	// Bytes the client sent behind its request head, such as a TLS ClientHello, may already be in
	// the server's read buffer, so they go upstream before the tunnel reads the connection.
	if n := buffered.Reader.Buffered(); n > 0 {
		early, _ := buffered.Reader.Peek(n)
		if _, err := upstream.Write(early); err != nil {
			return
		}
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, client); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, upstream); done <- struct{}{} }()
	// Either side's end ends the tunnel: the deferred closes stop the other copy.
	<-done
}

// dial opens the connection upstream and logs the request's line: 502 when it fails, pass when
// it opens.
func (p *proxy) dial(ctx context.Context, network, address, target string) (net.Conn, error) {
	conn, err := p.dialer.DialContext(ctx, network, address)
	if err != nil {
		p.log.Printf("502 %s: %v", target, err)
		return nil, err
	}
	p.log.Printf("pass %s", target)
	return conn, nil
}

// refused answers 504 for a faulted host, before any connection upstream.
func (p *proxy) refused(w http.ResponseWriter, host, target string) bool {
	if !p.faults(host) {
		return false
	}
	p.log.Printf("504 %s", target)
	answer(w, http.StatusGatewayTimeout, "injected fault")
	return true
}

func (p *proxy) faults(host string) bool {
	if len(p.hosts) == 0 {
		return true
	}
	host = strings.ToLower(host)
	for _, faulted := range p.hosts {
		if host == faulted || strings.HasSuffix(host, "."+faulted) {
			return true
		}
	}
	return false
}

// answer is the proxy's own answer, on a connection it then closes.
func answer(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Connection", "close")
	http.Error(w, "ci-fault-proxy: "+reason, status)
}
