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
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/listenerwire"
)

//go:embed testdata/rosterfront/sessions.json
var rosterFrontFixture []byte

const (
	rosterFrontRegistryRoute    = "/v1/registry/"
	rosterFrontRegistrationView = "registration"
	rosterFrontLive             = "live"
	rosterFrontDelivery         = "consumer"
	rosterFrontEncodeEvery      = time.Second
	rosterFrontAll              = -1
	rosterFrontSpreadMs         = 90_000
)

type rosterFront struct {
	upstream  *url.URL
	transport http.RoundTripper
	lg        *log.Logger
	now       func() time.Time
	ids       []string
	index     map[string]int
	total     int
	synthetic []listenerwire.SessionInfo
	behind    []int64

	mu        sync.Mutex
	encoded   []byte
	ends      []int
	encodedAt time.Time
}

func newRosterFront(upstream *url.URL, ids []string, total int, lg *log.Logger) *rosterFront {
	f := &rosterFront{upstream: upstream, transport: keepingTransport(driverIdleConns), lg: lg, now: time.Now, ids: ids, index: make(map[string]int, len(ids)), total: total}
	for k, id := range ids {
		f.index[id] = k
	}
	return f
}

func rosterFrontPadIDs(n int) []string {
	ids := make([]string, n)
	for k := range ids {
		ids[k] = listseed.SessionID(k)
	}
	return ids
}

func newRosterPadFront(upstream *url.URL, pad int, fixture []listenerwire.SessionInfo, now func() time.Time, lg *log.Logger) (*rosterFront, error) {
	if len(fixture) == 0 {
		return nil, errors.New("roster-front: the fixture holds no session to clone")
	}
	f := newRosterFront(upstream, rosterFrontPadIDs(pad), pad, lg)
	f.now = now
	f.synthetic, f.behind = syntheticSessions(fixture, f.ids, now())
	_, _, err := f.rows()
	return f, err
}

func syntheticSessions(fixture []listenerwire.SessionInfo, ids []string, now time.Time) ([]listenerwire.SessionInfo, []int64) {
	var newest int64
	for _, row := range fixture {
		newest = max(newest, row.LastSeen)
	}
	out, behind := make([]listenerwire.SessionInfo, len(ids)), make([]int64, len(ids))
	for k, id := range ids {
		row := fixture[k%len(fixture)]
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
		behind[k] = newest - row.LastSeen
		s.LastSeen = now.UnixMilli() - behind[k] - int64((k*7919)%rosterFrontSpreadMs)
		s.UpdatedAt = s.LastSeen + (row.UpdatedAt - row.LastSeen)
		out[k] = s
	}
	return out, behind
}

func rosterFrontSession(id string, lastSeen int64) listenerwire.SessionInfo {
	fields := registrationFieldsOf(id, []string{contracts.LegacyAgentSubject(id)})
	machine := "loadtest-" + id
	return listenerwire.SessionInfo{SessionID: id, State: rosterFrontLive, MachineID: machine, Host: machine, Dir: fields.Dir, Title: fields.Title,
		Capabilities: fields.Capabilities, SelfSubscribed: fields.SelfSubscribed, Topics: fields.Topics, Roles: []string{},
		UpdatedAt: lastSeen, LastSeen: lastSeen, Delivery: rosterFrontDelivery}
}

func (f *rosterFront) session(k int, now time.Time) listenerwire.SessionInfo {
	at := now.UnixMilli()
	if f.synthetic != nil {
		s := f.synthetic[k]
		beats := (at - f.behind[k] - s.LastSeen) / rosterFrontSpreadMs * rosterFrontSpreadMs
		s.LastSeen, s.UpdatedAt = s.LastSeen+beats, s.UpdatedAt+beats
		return s
	}
	return rosterFrontSession(f.ids[k], at-(at+int64(k)*7919)%contracts.SessionHeartbeat.Milliseconds())
}

func (f *rosterFront) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	proxy := httputil.ReverseProxy{Transport: f.transport, ErrorLog: f.lg, Rewrite: f.toListener,
		ModifyResponse: func(resp *http.Response) error {
			if err := f.withAdded(r, resp); err != nil {
				return err
			}
			standInAnswer(w)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return
			}
			f.lg.Printf("%s %s: the listener gave no answer to pass on: %v", r.Method, r.URL.Path, err)
			w.WriteHeader(http.StatusBadGateway)
		}}
	proxy.ServeHTTP(w, r)
}

func rosterFrontReads(r *http.Request) (list, registry bool) {
	if r.Method != http.MethodGet {
		return false, false
	}
	return r.URL.Path == listenerSessionsRoute, strings.HasPrefix(r.URL.Path, rosterFrontRegistryRoute)
}

func (f *rosterFront) toListener(p *httputil.ProxyRequest) {
	p.SetURL(f.upstream)
	p.Out.URL.RawQuery = p.In.URL.RawQuery
	for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
		if values, ok := p.In.Header[name]; ok {
			p.Out.Header[name] = values
		}
	}
	if list, registry := rosterFrontReads(p.In); list || registry {
		p.Out.Header.Del("Accept-Encoding")
	}
}

func (f *rosterFront) withAdded(r *http.Request, resp *http.Response) error {
	list, registry := rosterFrontReads(r)
	switch {
	case list && resp.StatusCode == http.StatusOK:
		return f.addToList(r.URL.Query(), resp)
	case registry && resp.StatusCode == http.StatusNotFound:
		return f.answerRegistry(strings.TrimPrefix(r.URL.Path, rosterFrontRegistryRoute), r.URL.Query().Get("view"), resp)
	}
	return nil
}

func (f *rosterFront) answerRegistry(id, view string, resp *http.Response) error {
	k, added := f.index[id]
	if !added {
		return nil
	}
	s := f.session(k, f.now())
	var answer any = s
	switch view {
	case "":
	case rosterFrontRegistrationView:
		answer = listenerwire.SessionRegistration{SessionID: id, State: s.State, LastSeen: s.LastSeen, UpdatedAt: s.UpdatedAt}
	default:
		return nil
	}
	body, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	resp.StatusCode, resp.Status = http.StatusOK, "200 OK"
	rosterFrontBody(resp, body, []byte("\n"))
	return nil
}

func rosterFrontBody(resp *http.Response, parts ...[]byte) {
	_ = resp.Body.Close()
	length, readers := 0, make([]io.Reader, len(parts))
	for i, part := range parts {
		length += len(part)
		readers[i] = bytes.NewReader(part)
	}
	resp.Body, resp.ContentLength = io.NopCloser(io.MultiReader(readers...)), int64(length)
	resp.Header.Set("Content-Length", strconv.Itoa(length))
}

func (f *rosterFront) addToList(query url.Values, resp *http.Response) error {
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read its sessions: %w", err)
	}
	listed := bytes.TrimSpace(body)
	if !bytes.HasPrefix(listed, []byte("[")) || !bytes.HasSuffix(listed, []byte("]")) {
		rosterFrontBody(resp, body)
		return nil
	}
	added, err := f.added(query, listed)
	if err != nil {
		return err
	}
	listed = listed[:len(listed)-1]
	var comma []byte
	if len(added) > 0 && len(bytes.TrimSpace(listed)) > 1 {
		comma = []byte(",")
	}
	rosterFrontBody(resp, listed, comma, added, []byte("]\n"))
	return nil
}

func (f *rosterFront) added(query url.Values, listed []byte) ([]byte, error) {
	var rows []struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal(listed, &rows); err != nil {
		return nil, fmt.Errorf("read the sessions it lists: %w", err)
	}
	held := make(map[string]bool, len(rows))
	for _, row := range rows {
		held[row.ID] = true
	}
	dir, title := query.Get("dir"), query.Get("title")
	if !query.Has("ids") && dir == "" && title == "" {
		encoded, ends, err := f.rows()
		if err != nil {
			return nil, err
		}
		whole := make([]byte, 0, len(encoded))
		for _, k := range f.beside(held) {
			start := 0
			if k > 0 {
				start = ends[k-1]
			}
			whole = append(whole, encoded[start:ends[k]]...)
		}
		return bytes.TrimSuffix(whole, []byte(",")), nil
	}
	now := f.now()
	var added [][]byte
	for _, k := range f.asked(query, held) {
		s := f.session(k, now)
		if !strings.Contains(s.Dir, dir) || !strings.Contains(s.Title, title) {
			continue
		}
		row, err := json.Marshal(s)
		if err != nil {
			return nil, err
		}
		added = append(added, row)
	}
	return bytes.Join(added, []byte(",")), nil
}

func (f *rosterFront) beside(held map[string]bool) []int {
	var added []int
	for k, id := range f.ids {
		if f.total != rosterFrontAll && len(held)+len(added) >= f.total {
			break
		}
		if !held[id] {
			added = append(added, k)
		}
	}
	return added
}

func (f *rosterFront) asked(query url.Values, held map[string]bool) []int {
	if !query.Has("ids") {
		return f.beside(held)
	}
	var asked []int
	for field := range strings.SplitSeq(query.Get("ids"), ",") {
		k, added := f.index[strings.TrimSpace(field)]
		if added && !held[f.ids[k]] && !slices.Contains(asked, k) {
			asked = append(asked, k)
		}
	}
	return asked
}

func (f *rosterFront) rows() ([]byte, []int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if f.encoded != nil && now.Sub(f.encodedAt) < rosterFrontEncodeEvery {
		return f.encoded, f.ends, nil
	}
	encoded, ends := make([]byte, 0, len(f.encoded)), make([]int, 0, len(f.ids))
	for k := range f.ids {
		row, err := json.Marshal(f.session(k, now))
		if err != nil {
			return nil, nil, err
		}
		encoded = append(append(encoded, row...), ',')
		ends = append(ends, len(encoded))
	}
	f.encoded, f.ends, f.encodedAt = encoded, ends, now
	return encoded, ends, nil
}

type rosterFrontOptions struct {
	listen   string
	upstream *url.URL
	ids      []string
	total    int
	adds     string
}

func rosterFrontArgs(args []string) (rosterFrontOptions, error) {
	fs := newCommandFlagSet("roster-front", "-listen <addr> -upstream <url> [-sessions <file> | -pad <n>]",
		"Passes every request on to the Envoy listener at -upstream, unchanged, its Authorization header too, and adds live sessions\n"+
			"to two of its answers: GET /v1/sessions, whole or with ids=, and GET /v1/registry/<id> of an added session.\n"+
			"With -sessions, an added session has the fields of one the driver registers and a last_seen within a heartbeat of now,\n"+
			"and an id that the listener lists is not added. With -pad, it is a copy of a row of testdata/rosterfront/sessions.json,\n"+
			"some of them unresponsive, made once as the command starts.\n"+
			"An answer of the listener's that is a refusal passes as it is. No added session is on the bus or in the listener.")
	listen := fs.String("listen", "", "address to serve http on (required)")
	upstream := fs.String("upstream", "", "the listener's base URL, such as http://listener:9020 (required)")
	sessions := fs.String("sessions", "", "loadgen roster-sessions' file, each of whose ids is added; the replay takes the same file as run -roster-sessions")
	pad := fs.Int("pad", 22890, "without -sessions: the sessions the whole list answers, the listener's own and then made-up ones up to this count")
	if err := parseCommandFlags(fs, args); err != nil {
		return rosterFrontOptions{}, err
	}
	padded := false
	fs.Visit(func(fl *flag.Flag) { padded = padded || fl.Name == "pad" })
	switch {
	case fs.NArg() > 0:
		return rosterFrontOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *listen == "" || *upstream == "":
		return rosterFrontOptions{}, errors.New("-listen and -upstream are required")
	case *sessions != "" && padded:
		return rosterFrontOptions{}, errors.New("give -sessions or -pad, not both: -sessions adds each id of its file, however many the listener lists")
	case *pad < 0:
		return rosterFrontOptions{}, fmt.Errorf("-pad must be 0 or more, not %d", *pad)
	}
	up, err := url.Parse(*upstream)
	if err != nil || (up.Scheme != "http" && up.Scheme != "https") || up.Host == "" {
		return rosterFrontOptions{}, fmt.Errorf("-upstream %q is no base URL of a listener, such as http://listener:9020", redactURL(*upstream))
	}
	opts := rosterFrontOptions{listen: *listen, upstream: up, total: *pad, adds: fmt.Sprintf("made-up sessions up to %d", *pad)}
	if *sessions != "" {
		rec, err := readRosterSessions(*sessions)
		if err != nil {
			return rosterFrontOptions{}, fmt.Errorf("-sessions: %w", err)
		}
		opts.ids, opts.total, opts.adds = rec.IDs, rosterFrontAll, rec.says()
	}
	return opts, nil
}

func runRosterFront(args []string) error {
	opts, err := rosterFrontArgs(args)
	if err != nil {
		return err
	}
	lg := newLogger("roster-front")
	ln, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return err
	}
	front := newRosterFront(opts.upstream, opts.ids, opts.total, lg)
	if opts.total != rosterFrontAll {
		var fixture []listenerwire.SessionInfo
		if err := json.Unmarshal(rosterFrontFixture, &fixture); err != nil {
			return fmt.Errorf("the embedded fixture testdata/rosterfront/sessions.json: %w", err)
		}
		if front, err = newRosterPadFront(opts.upstream, opts.total, fixture, time.Now, lg); err != nil {
			return err
		}
	}
	server := &http.Server{Handler: countStandIn(front, lg, func(*http.Request) string { return rosterFrontKey }, rosterFrontKey), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	served := make(chan error, 1)
	go func() { served <- server.Serve(ln) }()
	standInServing(lg, "http", ln.Addr(), fmt.Sprintf("listening on %s in front of the listener at %s, its session list with %s", ln.Addr(), redactURL(opts.upstream.String()), opts.adds))
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return server.Shutdown(shutdown)
}
