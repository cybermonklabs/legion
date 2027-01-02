package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	agentSessionsFile = "agent-sessions.json"
	// newAgentSessionsPerHour is how many sessions make their first request in an hour of production.
	newAgentSessionsPerHour = 36
	agentSessionPrimers     = 16
	agentSessionPrimeTries  = 10
)

// agentSessions gives each request that the mix makes with its one broker token to one of many sessions.
// Dispatch takes locks and keeps records for each session, so a load from one session waits where
// production does not. A larger load has more sessions, and each of them sends what it sends today.
type agentSessions struct {
	held   int
	all    agentSessionShares
	routes map[string]*agentSessionShares
	random func() float64
	run    string

	mu         sync.Mutex
	multiple   func(time.Time) float64
	successors map[int]string
	nextNew    time.Time
	born       int
	started    int
	from       time.Time
	sent       map[string]int64
}

type agentSessionsReport struct {
	Sessions int     `json:"sessions"`
	New      int     `json:"new"`
	Requests int64   `json:"requests"`
	Busiest  float64 `json:"busiest_share"`
	Ten      float64 `json:"ten_busiest_share"`
}

// spreadAgentWrites are the writes that any session may make. Each other write keeps the mix's own
// session, which wrote the rows that it changes.
var spreadAgentWrites = map[string]bool{
	"POST /api/v1/artifacts/{id}/edits":         true,
	"POST /api/v1/issues/{key}/artifacts":       true,
	"POST /api/v1/issues/{key}/comments":        true,
	"POST /api/v1/issues/{key}/results":         true,
	"POST /api/v1/issues/{key}/results/dry-run": true,
	"POST /api/v1/markdown/file-round-trip":     true,
	"POST /api/v1/markdown/round-trip":          true,
	"POST /api/v1/projects/{key}/artifacts":     true,
}

// agentSessionSpread is what each session sent in an hour of production, without the session's id: its
// requests, the busiest session first, and for each route the pairs of a session's place in that list
// and its requests of the route.
type agentSessionSpread struct {
	Requests []float64               `json:"requests_by_session"`
	Routes   map[string][][2]float64 `json:"routes"`
}

type agentSessionShares struct {
	places []int
	upTo   []float64
}

func (w *agentSessionShares) add(place int, requests float64) {
	if n := len(w.upTo); n > 0 {
		requests += w.upTo[n-1]
	}
	w.places, w.upTo = append(w.places, place), append(w.upTo, requests)
}

func (w *agentSessionShares) draw(random float64) int {
	last := len(w.upTo) - 1
	at, _ := slices.BinarySearch(w.upTo, random*w.upTo[last])
	return w.places[min(at, last)]
}

func readAgentSessions(path string, multiple float64) (*agentSessions, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var spread agentSessionSpread
	if err := json.Unmarshal(raw, &spread); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	s, err := newAgentSessions(spread, multiple, strconv.FormatInt(time.Now().Unix(), 10))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func newAgentSessions(spread agentSessionSpread, multiple float64, run string) (*agentSessions, error) {
	s := &agentSessions{held: len(spread.Requests), routes: map[string]*agentSessionShares{}, random: rand.Float64, run: run,
		multiple: func(time.Time) float64 { return multiple }, successors: map[int]string{}, sent: map[string]int64{}}
	if s.held == 0 {
		return nil, errors.New("it names no session's requests")
	}
	for place, requests := range spread.Requests {
		if requests <= 0 {
			return nil, fmt.Errorf("session %d has no requests", place)
		}
		s.all.add(place, requests)
	}
	for route, pairs := range spread.Routes {
		shares := &agentSessionShares{}
		for _, pair := range pairs {
			if place := int(pair[0]); place < 0 || place >= s.held || pair[1] <= 0 {
				return nil, fmt.Errorf("%s names session %g of %d with %g requests", route, pair[0], s.held, pair[1])
			}
			shares.add(int(pair[0]), pair[1])
		}
		if len(pairs) > 0 {
			s.routes[route] = shares
		}
	}
	return s, nil
}

// measure counts the requests from that moment on. multiple, where it is given, is the load's multiple
// of production's at each moment.
func (s *agentSessions) measure(from time.Time, multiple func(time.Time) float64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.from, s.started = from, 0
	if multiple != nil {
		s.multiple = multiple
	}
	clear(s.sent)
}

func (s *agentSessions) count(session string, now time.Time) {
	if !now.Before(s.from) {
		s.sent[session]++
	}
}

func heldAgentSession(at int) string { return mixBrokerSession + "_" + strconv.Itoa(at+1) }

// next is the session that a request of the route goes out as: one of those that send it in production.
func (s *agentSessions) next(route string, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	multiple := s.multiple(now)
	shares := cmp.Or(s.routes[route], &s.all)
	at := s.replica(shares.draw(s.random()), multiple)
	every := time.Duration(float64(time.Hour) / (newAgentSessionsPerHour * multiple))
	if s.nextNew.IsZero() {
		s.nextNew = now.Add(every)
	}
	if !now.Before(s.nextNew) {
		s.nextNew = s.nextNew.Add(every)
		if s.born++; !now.Before(s.from) {
			s.started++
		}
		at = s.replica(int(s.random()*float64(s.held)), multiple)
		s.successors[at] = mixBrokerSession + "_" + s.run + "_" + strconv.Itoa(s.born)
	}
	name := s.successors[at]
	if name == "" {
		name = heldAgentSession(at)
	}
	s.count(name, now)
	return name
}

// replica is one of the sessions that send what production's session at that place sends. At 10.4 times
// the load there are ten of them, and one more that sends 0.4 of it.
func (s *agentSessions) replica(place int, multiple float64) int {
	return int(s.random()*multiple)*s.held + place
}

func (s *agentSessions) credential(req mixRequest, own *callerCredential) *callerCredential {
	if s == nil || own == nil || req.credentialKey() != accesslog.KindBrokerToken {
		return own
	}
	if _, _, _, named := splitAuthorBrokerToken(own.token); named {
		return own
	}
	mount := req.entry.Method + " " + req.entry.Route
	if mixOwnSessionReads[mount] || req.method != http.MethodGet && !spreadAgentWrites[mount] {
		s.mu.Lock()
		s.count(mixBrokerSession, time.Now())
		s.mu.Unlock()
		return own
	}
	return &callerCredential{token: authorBrokerToken(own.token, s.next(mount, time.Now()), ""), key: own.key}
}

// prime has each session that a load of up to most times production's can send from make one request, so
// that no first use of a session falls into the run but those of the new ones.
func (s *agentSessions) prime(ctx context.Context, a *api, own *callerCredential, most float64) (int, error) {
	sessions := s.held * int(math.Ceil(most))
	places := make(chan int)
	failures := make(chan error, agentSessionPrimers)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var primers sync.WaitGroup
	for range agentSessionPrimers {
		primers.Go(func() {
			for at := range places {
				if err := primeAgentSession(ctx, a, &callerCredential{token: authorBrokerToken(own.token, heldAgentSession(at), ""), key: own.key}); err != nil {
					failures <- fmt.Errorf("the first request of the session %s: %w", heldAgentSession(at), err)
					cancel()
					return
				}
			}
		})
	}
	for at := 0; at < sessions && ctx.Err() == nil; at++ {
		select {
		case places <- at:
		case <-ctx.Done():
		}
	}
	close(places)
	primers.Wait()
	select {
	case err := <-failures:
		return sessions, err
	default:
		return sessions, ctx.Err()
	}
}

func primeAgentSession(ctx context.Context, a *api, credential *callerCredential) error {
	var res callResult
	for range agentSessionPrimeTries {
		res = a.send(ctx, http.MethodGet, "/api/v1/whoami", who{}, "", nil, "", sendOptions{credential: credential, userAgent: mixReplayAgent})
		if res.err == nil && res.status == http.StatusOK {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errors.Join(res.err, fmt.Errorf("HTTP %d %s", res.status, res.code))
}

func (s *agentSessions) report() agentSessionsReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := agentSessionsReport{Sessions: len(s.sent), New: s.started}
	counts := slices.SortedFunc(maps.Values(s.sent), func(a, b int64) int { return int(b - a) })
	var ten int64
	for i, n := range counts {
		if r.Requests += n; i < 10 {
			ten += n
		}
	}
	if r.Requests > 0 {
		r.Busiest, r.Ten = float64(counts[0])/float64(r.Requests), float64(ten)/float64(r.Requests)
	}
	return r
}

func (r agentSessionsReport) String() string {
	return fmt.Sprintf("%d sessions sent the agents' %d requests, %d of them new ones; the busiest sent %.1f %% and the ten busiest %.1f %%", r.Sessions, r.Requests, r.New, 100*r.Busiest, 100*r.Ten)
}

func (st *step) primeAgentSessions(ctx context.Context, a *api, most float64) error {
	path := st.cfg.mixReplay.opt.agentSessionsPath
	if path == "" {
		return nil
	}
	own := st.cfg.mixReplay.credentials[accesslog.KindBrokerToken]
	if own == nil {
		return fmt.Errorf("-%s needs -broker-token-file, the token that its sessions share", mixAgentSessionsFlag)
	}
	s, err := readAgentSessions(path, st.cfg.mixReplay.opt.multiple())
	if err != nil {
		return err
	}
	from := time.Now()
	n, err := s.prime(ctx, a, own, most)
	if err != nil {
		return err
	}
	st.mix.sessions = s
	st.lg.Printf("%d sessions made their first request in %s", n, time.Since(from).Round(time.Second))
	return nil
}

func (st *step) reportAgentSessions() {
	if st.mix == nil || st.mix.sessions == nil {
		return
	}
	r := st.mix.sessions.report()
	st.lg.Print(r)
	writeJSONFile(filepath.Join(st.cfg.out, agentSessionsFile), r, 0o644, st.lg)
}

const mixAgentSessionsFlag = "agent-sessions"

const mixAgentSessionsHelp = "JSON file of what each session sent in an hour of production (agentSessionSpread). The mix's one broker token then speaks for that many sessions times the load, each with today's requests; " +
	"the broker's stand-in must know the token. Without it every such request comes from one session"

// authorBrokerToken is token with a session and its person written after it. The broker's stand-in
// alone reads them and answers with that session (stubBroker.introspect), so the load speaks for many
// sessions without a minted token for each.
func authorBrokerToken(token, session, person string) string {
	enc := base64.RawURLEncoding
	return token + "." + enc.EncodeToString([]byte(session)) + "." + enc.EncodeToString([]byte(person))
}

func splitAuthorBrokerToken(presented string) (token, session, person string, ok bool) {
	parts := strings.Split(presented, ".")
	if len(parts) != 3 {
		return "", "", "", false
	}
	enc := base64.RawURLEncoding
	id, err := enc.DecodeString(parts[1])
	who, whoErr := enc.DecodeString(parts[2])
	if err != nil || whoErr != nil || len(id) == 0 {
		return "", "", "", false
	}
	return parts[0], string(id), string(who), true
}
