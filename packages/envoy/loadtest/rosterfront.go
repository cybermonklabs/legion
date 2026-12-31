package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

//go:embed testdata/rosterfront/sessions.json
var rosterFrontFixture []byte

const rosterFrontSpreadMs = 90_000

const rosterFrontFixtureLagMs = 324695

const rosterFrontMillisDigits = 13

type rosterFront struct {
	upstream  *url.URL
	client    *http.Client
	proxy     *httputil.ReverseProxy
	pad       int
	clock     clock.Clock
	synthetic []byte
	ends      []int
	beats     []syntheticBeat
	copies    sync.Pool
}

type syntheticBeat struct {
	at, lag, lead       int64
	lastSeen, updatedAt int
}

func (b syntheticBeat) lastSeenAt(now int64) int64 {
	since := (now - b.at) % rosterFrontSpreadMs
	if since < 0 {
		since += rosterFrontSpreadMs
	}
	return now - since - b.lag
}

func newRosterFront(upstream *url.URL, pad int, fixture []listenerwire.SessionInfo, clk clock.Clock) (*rosterFront, error) {
	if len(fixture) == 0 {
		return nil, errors.New("roster-front: the fixture holds no session to clone")
	}
	f := &rosterFront{upstream: upstream, pad: pad, clock: clk, client: &http.Client{Timeout: 30 * time.Second},
		proxy: httputil.NewSingleHostReverseProxy(upstream)}
	f.proxy.FlushInterval = -1
	sessions, beats := syntheticSessions(fixture, pad, clk.Now())
	for i, session := range sessions {
		row, err := json.Marshal(session)
		if err != nil {
			return nil, err
		}
		lastSeen, err := millisAt(row, "last_seen", session.LastSeen)
		if err != nil {
			return nil, err
		}
		updatedAt, err := millisAt(row, "updated_at", session.UpdatedAt)
		if err != nil {
			return nil, err
		}
		beats[i].lastSeen, beats[i].updatedAt = len(f.synthetic)+lastSeen, len(f.synthetic)+updatedAt
		f.synthetic = append(append(f.synthetic, row...), ',')
		f.ends = append(f.ends, len(f.synthetic))
	}
	f.beats = beats
	f.copies.New = func() any {
		b := make([]byte, 0, len(f.synthetic))
		return &b
	}
	return f, nil
}

func millisAt(row []byte, field string, v int64) (int, error) {
	key := `"` + field + `":`
	value := strconv.AppendInt([]byte(key), v, 10)
	at := bytes.Index(row, value)
	if at < 0 || len(value)-len(key) != rosterFrontMillisDigits {
		return 0, fmt.Errorf("roster-front: a synthetic session holds no %s of %d digits: %s", field, rosterFrontMillisDigits, row)
	}
	return at + len(key), nil
}

func syntheticSessions(fixture []listenerwire.SessionInfo, n int, now time.Time) ([]listenerwire.SessionInfo, []syntheticBeat) {
	var newest int64
	for _, row := range fixture {
		newest = max(newest, row.LastSeen)
	}
	out := make([]listenerwire.SessionInfo, n)
	beats := make([]syntheticBeat, n)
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
		beat := syntheticBeat{at: now.UnixMilli() - int64((k*7919)%rosterFrontSpreadMs),
			lag: newest - row.LastSeen, lead: row.UpdatedAt - row.LastSeen}
		s.LastSeen = beat.lastSeenAt(now.UnixMilli())
		s.UpdatedAt = s.LastSeen + beat.lead
		out[k], beats[k] = s, beat
	}
	return out, beats
}

func (f *rosterFront) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == listenerSessionsRoute {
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
		maps.Copy(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		http.Error(w, "roster-front: the listener's sessions do not decode: "+err.Error(), http.StatusBadGateway)
		return
	}
	head := make([]byte, 0, len(body)+2)
	head = append(head, '[')
	for index, row := range rows {
		if index > 0 {
			head = append(head, ',')
		}
		head = append(head, row...)
	}
	var synthetic []byte
	if n := f.pad - len(rows); n > 0 {
		if len(rows) > 0 {
			head = append(head, ',')
		}
		buf := f.syntheticAt(n, f.clock.Now())
		defer f.copies.Put(buf)
		synthetic = (*buf)[:len(*buf)-1]
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(head)+len(synthetic)+1))
	w.WriteHeader(http.StatusOK)
	for _, part := range [][]byte{head, synthetic, []byte("]")} {
		if _, err := w.Write(part); err != nil {
			return
		}
	}
}

func (f *rosterFront) syntheticAt(n int, now time.Time) *[]byte {
	buf := f.copies.Get().(*[]byte)
	b := append((*buf)[:0], f.synthetic[:f.ends[n-1]]...)
	ms := now.UnixMilli()
	for _, beat := range f.beats[:n] {
		lastSeen := beat.lastSeenAt(ms)
		putMillis(b[beat.lastSeen:], lastSeen)
		putMillis(b[beat.updatedAt:], lastSeen+beat.lead)
	}
	*buf = b
	return buf
}

func putMillis(b []byte, v int64) {
	for i := rosterFrontMillisDigits - 1; i >= 0; i-- {
		b[i] = byte('0' + v%10)
		v /= 10
	}
}

func runRosterFront(args []string) error {
	fs := newCommandFlagSet("roster-front", flag.ExitOnError)
	listen := fs.String("listen", "", "the address the front listens on, host:port (required)")
	upstream := fs.String("upstream", "", "the listener's base URL, such as http://127.0.0.1:<the stack's listener port> (required)")
	pad := fs.Int("pad", listSeedSizes().Sessions, "the sessions GET /v1/sessions answers: the listener's own, then synthetic ones, ses-list-00000 onward as loadgen seed-lists names them, up to this count (default the list seed's roster size)")
	if err := parseArgs(fs, args); err != nil {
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
	front, err := newRosterFront(up, *pad, fixture, clock.Real())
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
