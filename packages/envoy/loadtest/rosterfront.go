package main

import (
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
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// rosterFrontFixture is the stack's own listener's answer to GET /v1/sessions?include=unresponsive
// with three sessions registered as loadgen registers them, one of them unresponsive and one in a
// tmux pane (README.md, "The roster front", says how it was captured). The front's synthetic
// sessions are cloned from its rows, so they carry every field a real answer carries.
//
//go:embed testdata/rosterfront/sessions.json
var rosterFrontFixture []byte

// rosterFrontSpreadMs is the span the synthetic sessions' last_seen spreads over before the
// newest row of the fixture: the 90 s between two heartbeats of a live session
// (contracts.SessionHeartbeat), so the list's order by last_seen is the order of a fleet's.
const rosterFrontSpreadMs = 90_000

// rosterFront is what stands between Dispatch and the stack's listener (dispatch://INFRA-7293,
// plan task 2): it passes every request to the listener and back unchanged, but on
// GET /v1/sessions it answers the listener's own sessions followed by synthetic ones, up to the
// pad count. So Dispatch sees a roster of the pad's size (22,890 sessions, ten times production's
// list) while the listener holds only the sessions the step registers: a roster of that size made
// by registrations would make a JetStream consumer for each and measure the listener, which is
// not what the agents lists are judged on, and the synthetic sessions stay fixed for the whole
// run, so two builds read one roster.
type rosterFront struct {
	upstream *url.URL
	client   *http.Client
	proxy    *httputil.ReverseProxy
	pad      int
	// synthetic holds the encoded synthetic sessions, one after another, each followed by a comma;
	// ends[i] is where the i'th one's comma ends, so the first n are synthetic[:ends[n-1]] and an
	// answer encodes none of them again.
	synthetic []byte
	ends      []int
}

// newRosterFront is the front of the listener at upstream that pads GET /v1/sessions to pad
// sessions with rows cloned from fixture, their last_seen counted back from now.
func newRosterFront(upstream *url.URL, pad int, fixture []listenerwire.SessionInfo, now time.Time) (*rosterFront, error) {
	if len(fixture) == 0 {
		return nil, errors.New("roster-front: the fixture holds no session to clone")
	}
	f := &rosterFront{upstream: upstream, pad: pad, client: &http.Client{Timeout: 30 * time.Second},
		proxy: httputil.NewSingleHostReverseProxy(upstream)}
	// Every other route passes through as it streams: a body the listener writes in pieces reaches
	// Dispatch in the same pieces.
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

// syntheticSessions are n sessions named as the list seed names its roster's sessions
// (listseed.SessionID, from 0 onward), so the padded roster is the sessions whose events and asks
// `loadgen seed-lists` wrote, and the agents list's open-ask counts and last activity read them as
// production's read its fleet's. The k'th is cloned from fixture row k mod
// its length: every field of that row, with the row's own session id replaced by the new one
// wherever the row names it (its directory, title, topics and tmux window), and its last_seen and
// updated_at moved so that it is as far behind now as the row was behind the fixture's newest,
// less a spread of up to rosterFrontSpreadMs that differs from one session to the next.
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

// sessions asks the listener for its sessions with the request's own query and headers (the
// bearer among them) and answers its rows, each as the listener wrote it, followed by as many
// synthetic ones as make the pad. An answer other than 200 - a refill's 503, a refused bearer -
// passes through as it came, and so does the listener's failure to answer at all, as a 502. The
// synthetic rows, most of the answer (about 11 MB at the list seed's pad), are written from the
// slice the front encoded at start, never copied: Dispatch fetches the roster every few seconds,
// on the machine whose server the run measures.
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
		// The synthetic rows end in a comma, which the closing bracket takes the place of.
		synthetic = f.synthetic[:f.ends[n-1]-1]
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

// runRosterFront is `loadgen roster-front`: the front of the stack's listener that Dispatch's
// ENVOY_URL names (a line of LOADTEST_DISPATCH_ENV), until SIGTERM or SIGINT.
func runRosterFront(args []string) error {
	fs := flag.NewFlagSet("roster-front", flag.ExitOnError)
	listen := fs.String("listen", "", "the address the front listens on, host:port (required)")
	upstream := fs.String("upstream", "", "the listener's base URL, such as http://127.0.0.1:<the stack's listener port> (required)")
	pad := fs.Int("pad", listSeedSizes().Sessions, "the sessions GET /v1/sessions answers: the listener's own, then synthetic ones up to this count (default the list seed's roster size)")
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
