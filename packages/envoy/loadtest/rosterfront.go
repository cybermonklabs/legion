package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

//go:embed testdata/rosterfront/sessions.json
var rosterFrontFixture []byte

const rosterFrontSpreadMs = 90_000

type rosterFront struct {
	upstream  *url.URL
	client    *http.Client
	proxy     *httputil.ReverseProxy
	pad       int
	synthetic []byte
	ends      []int
}

func newRosterFront(upstream *url.URL, pad int, fixture []listenerwire.SessionInfo, now time.Time) (*rosterFront, error) {
	if len(fixture) == 0 {
		return nil, errors.New("roster-front: the fixture holds no session to clone")
	}
	f := &rosterFront{upstream: upstream, pad: pad, client: &http.Client{Timeout: 30 * time.Second},
		proxy: httputil.NewSingleHostReverseProxy(upstream)}
	f.proxy.FlushInterval = -1
	for _, session := range syntheticSessions(fixture, pad, now) {
		row, err := json.Marshal(session)
		if err != nil {
			return nil, err
		}
		f.synthetic = append(append(f.synthetic, row...), ',')
		f.ends = append(f.ends, len(f.synthetic))
	}
	return f, nil
}

func syntheticSessions(fixture []listenerwire.SessionInfo, n int, now time.Time) []listenerwire.SessionInfo {
	var newest int64
	for _, row := range fixture {
		newest = max(newest, row.LastSeen)
	}
	out := make([]listenerwire.SessionInfo, n)
	for k := range n {
		row := fixture[k%len(fixture)]
		id := listseed.SessionID(k)
		own := func(s string) string { return strings.ReplaceAll(s, row.SessionID, id) }
		s := row
		s.SessionID = id
		s.Dir, s.Title = own(row.Dir), own(row.Title)
		s.Topics = make([]string, len(row.Topics))
		for i, topic := range row.Topics {
			s.Topics[i] = own(topic)
		}
		s.Capabilities = append([]string(nil), row.Capabilities...)
		s.Roles = append([]string(nil), row.Roles...)
		if row.TmuxPlace != nil {
			place := *row.TmuxPlace
			place.WindowName = own(place.WindowName)
			s.TmuxPlace = &place
		}
		s.LastSeen = now.UnixMilli() - (newest - row.LastSeen) - int64((k*7919)%rosterFrontSpreadMs)
		s.UpdatedAt = s.LastSeen + (row.UpdatedAt - row.LastSeen)
		out[k] = s
	}
	return out
}

func (f *rosterFront) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == listenerclient.SessionsRoute {
		f.sessions(w, r)
		return
	}
	f.proxy.ServeHTTP(w, r)
}

func (f *rosterFront) sessions(w http.ResponseWriter, r *http.Request) {
	target := *f.upstream
	target.Path = strings.TrimRight(target.Path, "/") + r.URL.Path
	target.RawQuery = r.URL.RawQuery
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target.String(), nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	req.Header = r.Header.Clone()
	resp, err := f.client.Do(req)
	if err != nil {
		http.Error(w, "roster-front: the listener did not answer: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, "roster-front: read the listener's answer: "+err.Error(), http.StatusBadGateway)
		return
	}
	if resp.StatusCode != http.StatusOK {
		for key, values := range resp.Header {
			w.Header()[key] = values
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return
	}
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(body, &rows); err != nil {
		http.Error(w, "roster-front: the listener's sessions do not decode: "+err.Error(), http.StatusBadGateway)
		return
	}
	listed, err := json.Marshal(rows)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if rows == nil {
		listed = []byte("[]")
	}
	var answer bytes.Buffer
	answer.Grow(len(listed) + len(f.synthetic))
	answer.Write(listed[:len(listed)-1])
	if n := f.pad - len(rows); n > 0 {
		if len(rows) > 0 {
			answer.WriteByte(',')
		}
		answer.Write(f.synthetic[:f.ends[n-1]-1])
	}
	answer.WriteByte(']')
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(answer.Bytes())
}

func runRosterFront(args []string) error {
	fs := newCommandFlagSet("roster-front", "[flags]", `the front of the stack's listener that pads GET /v1/sessions with synthetic
sessions up to -pad and passes every other request through`)
	listen := fs.String("listen", "", "the address the front listens on, host:port (required)")
	upstream := fs.String("upstream", "", "the listener's base URL, such as http://127.0.0.1:<the stack's listener port> (required)")
	pad := fs.Int("pad", 22890, "the sessions GET /v1/sessions answers: the listener's own, then synthetic ones up to this count")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *listen == "" || *upstream == "" {
		return errors.New("-listen and -upstream are required")
	}
	if *pad < 0 {
		return fmt.Errorf("-pad must be 0 or more, not %d", *pad)
	}
	up, err := url.Parse(*upstream)
	if err != nil || up.Scheme == "" || up.Host == "" {
		return fmt.Errorf("-upstream %q is not a base URL such as http://127.0.0.1:10004", *upstream)
	}
	var fixture []listenerwire.SessionInfo
	if err := json.Unmarshal(rosterFrontFixture, &fixture); err != nil {
		return fmt.Errorf("the embedded fixture testdata/rosterfront/sessions.json: %w", err)
	}
	front, err := newRosterFront(up, *pad, fixture, time.Now())
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	lg := log.New(os.Stderr, "roster-front: ", log.LstdFlags|log.LUTC)
	srv := &http.Server{Handler: front, ReadHeaderTimeout: 10 * time.Second, ErrorLog: lg}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	lg.Printf("listening on %s in front of %s: GET /v1/sessions answers the listener's sessions and synthetic ones up to %d", ln.Addr(), redactURL(*upstream), *pad)
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}
