package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dpopproof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
)

// holderOrigin and holderResource are the origin a holder serves and the route a probe presents
// its token to: what each DPoP proof the probe signs names.
const (
	holderOrigin   = "https://dispatch.revocation.test"
	holderResource = "/api/v1/sessions"
)

// staticAccount is a holder's own bearer at the broker: a listed caller's projected token.
type staticAccount string

func (a staticAccount) Read() (string, error) { return string(a), nil }

// spentProofs is one holder process's DPoP replay store, in this process's memory: each spent
// (jti, htu), dropped once it is older than any proof the library still accepts.
type spentProofs struct {
	mu    sync.Mutex
	seen  map[string]time.Time
	swept time.Time
}

func (s *spentProofs) CheckAndSetDPoPProofUsed(_ context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if s.seen == nil {
		s.seen = map[string]time.Time{}
	}
	if now.Sub(s.swept) > 30*time.Second {
		for key, at := range s.seen {
			if now.Sub(at) > 3*ciphertoken.ProofClockSkew {
				delete(s.seen, key)
			}
		}
		s.swept = now
	}
	key := jti + "\x00" + htu
	_, used := s.seen[key]
	s.seen[key] = now
	return used, nil
}

// flight is one introspection the holder's transport carried: when it left, when the broker's
// whole answer had been read, and what the answer said.
type flight struct {
	token    [32]byte
	sent     time.Time
	written  time.Time
	status   int
	active   bool
	validFor time.Duration
	hasValid bool
}

// held is one armed hold: the next carried request whose token match accepts waits, once the
// broker has answered it, until release is closed.
type held struct {
	match   func(tokens []string) bool
	written chan flight
	release chan struct{}
}

// fault is what the transport does in place of the broker for one request: nothing, a 503, or a
// wait until the request's own context ends.
type fault int

const (
	noFault fault = iota
	fault503
	faultHang
)

// holderTransport is a holder's transport to the broker. It records each flight of the tokens it
// tracks, counts every answer's status, delays each answer by delay once the broker has answered
// it, holds the next answer an armed hold matches, and, where inject names a fault for a request,
// answers that in the broker's place. Batch request construction supplies its observation tokens;
// scalar introspection's tokens are read from its form.
type holderTransport struct {
	base    http.RoundTripper
	delay   atomic.Int64
	inject  func(tokens []string) fault
	measure *transportMeasure

	mu      sync.Mutex
	holds   []*held
	tracked map[[32]byte]bool
	flights []flight
	status  map[int]int
}

func newHolderTransport() *holderTransport {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil
	base.MaxIdleConnsPerHost = 1024
	return newHolderTransportOver(base)
}

// newProductionTransport is a holderTransport over the transport the production consumers'
// verifiers introspect on. Dispatch's brokerTokenVerifier (cmd/dispatch) and the listener's
// (cmd/listener/brokerauth.go) pass ciphertoken no HTTP client, so it uses one of
// introspectTimeout on http.DefaultTransport: 2 idle connections per host and 100 in all. The
// base is a clone of that transport with Proxy nil, so no proxy setting of the run's environment
// is in the path, and nothing else changed, so tenfold mode measures what those consumers do.
func newProductionTransport() *holderTransport {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil
	return newHolderTransportOver(base)
}

func newHolderTransportOver(base *http.Transport) *holderTransport {
	return &holderTransport{base: base, tracked: map[[32]byte]bool{}, status: map[int]int{}}
}

// transportMeasure is what tenfold mode measures on a scalar verifier's transport: each
// introspection's send and round trip (its send to the broker's whole answer read), the valid_for
// of each live answer, how many requests went on a new connection and how many on a reused one
// (httptrace's GotConn), and each token's latest flights, whether or not the transport tracks it.
type transportMeasure struct {
	mu       sync.Mutex
	trips    []trip
	validFor map[string]int
	newConns int
	reused   int
	recent   map[[32]byte][]flight
}

// trip is one introspection's send and round trip.
type trip struct {
	sent time.Time
	took time.Duration
}

// recentFlights retains the preceding refreshes of each token.
const recentFlights = 4

func newTransportMeasure() *transportMeasure {
	return &transportMeasure{validFor: map[string]int{}, recent: map[[32]byte][]flight{}}
}

func (m *transportMeasure) gotConn(info httptrace.GotConnInfo) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if info.Reused {
		m.reused++
	} else {
		m.newConns++
	}
}

// record takes one answered introspection of tokens: its trip, each live answer's valid_for in
// seconds ("none" for a live answer whose valid_for ciphertoken.ValidFor refuses), and a flight
// of each token.
func (m *transportMeasure) record(tokens []string, answers []*oauthwire.Introspection, sent, written time.Time, status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.trips = append(m.trips, trip{sent: sent, took: written.Sub(sent)})
	for i, token := range tokens {
		f := flight{token: tokenKey(token), sent: sent, written: written, status: status}
		if i < len(answers) && answers[i] != nil && answers[i].Active {
			f.active = true
			key := "none"
			if validFor, err := ciphertoken.ValidFor(*answers[i]); err == nil {
				f.validFor, f.hasValid = validFor, true
				key = strconv.FormatFloat(validFor.Seconds(), 'f', -1, 64)
			}
			m.validFor[key]++
		}
		kept := m.recent[f.token]
		if len(kept) == recentFlights {
			kept = append(kept[:0], kept[1:]...)
		}
		m.recent[f.token] = append(kept, f)
	}
}

// flightsOf is token's latest flights, oldest first.
func (m *transportMeasure) flightsOf(token string) []flight {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.recent[tokenKey(token)])
}

// tripsBetween is the round trip of each introspection sent at or after from and before to.
func (m *transportMeasure) tripsBetween(from, to time.Time) []time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	var took []time.Duration
	for _, t := range m.trips {
		if !t.sent.Before(from) && t.sent.Before(to) {
			took = append(took, t.took)
		}
	}
	return took
}

// summary is the whole run's measure: every round trip, the valid_for counts, and the requests
// on new connections and on reused ones.
func (m *transportMeasure) summary() ([]time.Duration, map[string]int, int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	took := make([]time.Duration, len(m.trips))
	for i, t := range m.trips {
		took[i] = t.took
	}
	counts := make(map[string]int, len(m.validFor))
	for key, n := range m.validFor {
		counts[key] = n
	}
	return took, counts, m.newConns, m.reused
}

// callTiming is what a holderTransport reads and writes for the request whose context carries it
// (callTimingKey). The caller may set holdUntil, a moment the transport holds the broker's answer
// until once it has read it whole, and never past; where the answer was read at or after it, the
// transport holds nothing and sets holdPassed. The transport writes when the request left, when
// the broker's whole answer had been read, and how long it then held the answer (an armed hold,
// its delay and holdUntil).
type callTiming struct {
	holdUntil     time.Time
	holdPassed    bool
	sent, written time.Time
	held          time.Duration
	tokens        []string
}

type callTimingKey struct{}

func tokenKey(token string) [32]byte { return sha256.Sum256([]byte(token)) }

// track records the flights of token from now on.
func (h *holderTransport) track(token string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tracked[tokenKey(token)] = true
}

// setDelay makes every answer from now on wait d after the broker answered it.
func (h *holderTransport) setDelay(d time.Duration) { h.delay.Store(int64(d)) }

// hold arms a hold of the next request whose tokens match accepts.
func (h *holderTransport) hold(match func(tokens []string) bool) *held {
	armed := &held{match: match, written: make(chan flight, 1), release: make(chan struct{})}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.holds = append(h.holds, armed)
	return armed
}

// introspectionOf matches the request that carries token alone, or carries it first.
func introspectionOf(token string) func([]string) bool {
	return func(tokens []string) bool { return len(tokens) > 0 && tokens[0] == token }
}

// anyCall matches every request.
func anyCall([]string) bool { return true }

// flightsOf is every recorded flight of token, in the order each left.
func (h *holderTransport) flightsOf(token string) []flight {
	key := tokenKey(token)
	h.mu.Lock()
	defer h.mu.Unlock()
	var of []flight
	for _, f := range h.flights {
		if f.token == key {
			of = append(of, f)
		}
	}
	return of
}

// statuses is how many answers of each status the transport carried.
func (h *holderTransport) statuses() map[int]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.status)
}

func scalarTokens(r *http.Request) []string {
	if r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil
	}
	return form["token"]
}

func (h *holderTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	timing, _ := r.Context().Value(callTimingKey{}).(*callTiming)
	var tokens []string
	if r.URL.Path == batchPath {
		if timing == nil {
			return nil, errors.New("batch request has no observation tokens")
		}
		tokens = timing.tokens
	} else {
		tokens = scalarTokens(r)
	}
	if m := h.measure; m != nil {
		r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{GotConn: m.gotConn}))
	}
	if h.inject != nil {
		switch h.inject(tokens) {
		case fault503:
			h.mu.Lock()
			h.status[http.StatusServiceUnavailable]++
			h.mu.Unlock()
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 Service Unavailable", Proto: "HTTP/1.1",
				ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(bytes.NewReader([]byte(`{"code":"INJECTED","error":"the control's injected 503"}`))), Request: r}, nil
		case faultHang:
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
	}
	sent := time.Now()
	response, err := h.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	written := time.Now()
	response.Body = io.NopCloser(bytes.NewReader(body))
	var armed *held
	h.mu.Lock()
	h.status[response.StatusCode]++
	for i, hold := range h.holds {
		if hold.match(tokens) {
			armed = hold
			h.holds = append(h.holds[:i], h.holds[i+1:]...)
			break
		}
	}
	var tracked []int
	for i, token := range tokens {
		if h.tracked[tokenKey(token)] {
			tracked = append(tracked, i)
		}
	}
	h.mu.Unlock()
	// The body is decoded only for what reads it: a tracked token's flight, an armed hold's
	// answer, or the measure, so a renewer's batch answer is not decoded here as well as in renew.
	var answers []*oauthwire.Introspection
	if len(tracked) > 0 || armed != nil || h.measure != nil {
		answers = answersOf(r.URL.Path, response.StatusCode, body, len(tokens))
	}
	if h.measure != nil {
		h.measure.record(tokens, answers, sent, written, response.StatusCode)
	}
	recorded := make([]flight, 0, len(tracked))
	for _, i := range tracked {
		f := flight{token: tokenKey(tokens[i]), sent: sent, written: written, status: response.StatusCode}
		if i < len(answers) && answers[i] != nil {
			f.active = answers[i].Active
			if validFor, err := ciphertoken.ValidFor(*answers[i]); err == nil && answers[i].Active {
				f.validFor, f.hasValid = validFor, true
			}
		}
		recorded = append(recorded, f)
	}
	if armed != nil {
		first := flight{sent: sent, written: written, status: response.StatusCode}
		if len(answers) > 0 && answers[0] != nil {
			first.active = answers[0].Active
		}
		armed.written <- first
		select {
		case <-armed.release:
		case <-r.Context().Done():
		}
	}
	if delay := time.Duration(h.delay.Load()); delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
		}
	}
	if timing != nil && !timing.holdUntil.IsZero() {
		if wait := time.Until(timing.holdUntil); wait > 0 {
			select {
			case <-time.After(wait):
			case <-r.Context().Done():
			}
		} else {
			timing.holdPassed = true
		}
	}
	if timing != nil {
		timing.sent, timing.written, timing.held = sent, written, time.Since(written)
	}
	if len(recorded) > 0 {
		h.mu.Lock()
		h.flights = append(h.flights, recorded...)
		h.mu.Unlock()
	}
	return response, nil
}

// answersOf reads each position's answer of a scalar or batch introspection's body, nil where
// a position carries an error or the body is no answer.
func answersOf(path string, status int, body []byte, positions int) []*oauthwire.Introspection {
	if status != http.StatusOK {
		return nil
	}
	if path == batchPath {
		var read oauthwire.IntrospectionBatch
		if json.Unmarshal(body, &read) != nil {
			return nil
		}
		answers := make([]*oauthwire.Introspection, len(read.Results))
		for i, item := range read.Results {
			answers[i] = item.Answer
		}
		return answers
	}
	var read oauthwire.Introspection
	if json.Unmarshal(body, &read) != nil || positions == 0 {
		return nil
	}
	return []*oauthwire.Introspection{&read}
}

// newVerifier is a Dispatch's verifier of the broker at base, presenting the listed caller's
// token, through transport, with each introspection bounded by window. Its address bucket is
// wide, since a holder probing a revoked token every 100 ms introspects ten times a second.
//
// The window stands in for ciphertoken.IntrospectTimeout through WaitArm: the verifier bounds each
// introspection's context at IntrospectTimeout otherwise, and the transport ends its delay when
// that context ends and hands back the answer it held, so the exhausted row's answer delayed
// exhaustedDelay would arrive at IntrospectTimeout, inside its valid_for, and be admitted.
func newVerifier(base, accountToken string, transport *holderTransport, window time.Duration) (*ciphertoken.Verifier, error) {
	return ciphertoken.New(ciphertoken.Options{
		BrokerURL: base,
		Account:   staticAccount(accountToken),
		Origins:   []string{holderOrigin},
		Replay:    &spentProofs{},
		Address:   func(*http.Request) string { return "127.0.0.1" },
		HTTP:      &http.Client{Timeout: window, Transport: transport},
		WaitArm: func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, window)
		},
		AddressLimit: ratelimit.Limit{Every: time.Millisecond, Burst: 100000},
	})
}

// verify asks v to admit a request presenting token under the DPoP scheme with a fresh proof of
// key, as Dispatch's server asks it of every request.
func verify(ctx context.Context, v *ciphertoken.Verifier, key *ecdsa.PrivateKey, token string) (ciphertoken.Caller, error) {
	signed, err := dpopproof.Sign(key, http.MethodGet, holderOrigin+holderResource, "", dpopproof.TokenHash(token))
	if err != nil {
		return ciphertoken.Caller{}, fmt.Errorf("sign the proof: %w", err)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, holderOrigin+holderResource, nil)
	request.Header.Set("Authorization", "DPoP "+token)
	request.Header.Set("DPoP", signed)
	return v.Verify(ctx, request)
}

// decision is one probe of a holder: when the probe began, when its decision came, and whether it
// admitted, with why not.
type decision struct {
	started, decided time.Time
	admitted         bool
	why              string
}

// prober asks a holder to admit one credential every 100 ms and keeps each decision. After a refusal it
// waits for afterRefusal, where that is set.
type prober struct {
	decide       func(ctx context.Context) (bool, string)
	afterRefusal time.Duration
	mu           sync.Mutex
	seen         []decision
}

const probeEvery = 100 * time.Millisecond

// run probes until ctx ends.
func (p *prober) run(ctx context.Context, done *sync.WaitGroup) {
	defer done.Done()
	ticker := time.NewTicker(probeEvery)
	defer ticker.Stop()
	for {
		started := time.Now()
		admitted, why := p.decide(ctx)
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		p.seen = append(p.seen, decision{started: started, decided: time.Now(), admitted: admitted, why: why})
		p.mu.Unlock()
		if p.afterRefusal > 0 {
			ticker.Reset(probeEvery)
			if !admitted {
				ticker.Reset(p.afterRefusal)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *prober) decisions() []decision {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.seen)
}

// admittedSince reports whether a probe started at or after from was admitted.
func (p *prober) admittedSince(from time.Time) bool {
	for _, d := range p.decisions() {
		if d.admitted && !d.started.Before(from) {
			return true
		}
	}
	return false
}

// lastAdmission is the latest admitted decision, and false for none.
func (p *prober) lastAdmission() (decision, bool) {
	var last decision
	found := false
	for _, d := range p.decisions() {
		if d.admitted && (!found || d.decided.After(last.decided)) {
			last, found = d, true
		}
	}
	return last, found
}

// lastAdmissionReport describes the last admission relative to the revocation's send.
// A sample never admitted has no elapsed time, so its detail value is nil.
func lastAdmissionReport(last decision, found bool, sent time.Time) (string, any) {
	if !found {
		return "the sample was never admitted", nil
	}
	took := last.decided.Sub(sent)
	return fmt.Sprintf("last admission %.3f s after the send", took.Seconds()), seconds(took)
}

// verifierProbe is a prober of v on token.
func verifierProbe(v *ciphertoken.Verifier, key *ecdsa.PrivateKey, token string) *prober {
	return &prober{decide: func(ctx context.Context) (bool, string) {
		if _, err := verify(ctx, v, key, token); err != nil {
			return false, err.Error()
		}
		return true, ""
	}}
}

// outsideItsWindow is each admitted decision of token that came at or after the deadline of the
// latest live answer sent before it, its send plus its valid_for, with slack for the decision's
// own work after the verifier's check: a holder that counted validity from an answer's arrival
// admits past it.
func outsideItsWindow(decisions []decision, flights []flight, slack time.Duration) []time.Duration {
	var late []time.Duration
	for _, d := range decisions {
		if !d.admitted {
			continue
		}
		var latest *flight
		for i := range flights {
			f := &flights[i]
			if f.active && f.hasValid && !f.sent.After(d.decided) && (latest == nil || f.sent.After(latest.sent)) {
				latest = f
			}
		}
		if latest == nil {
			late = append(late, -1)
			continue
		}
		if past := d.decided.Sub(latest.sent.Add(latest.validFor)); past >= slack {
			late = append(late, past)
		}
	}
	return late
}

// --- The batch renewer ------------------------------------------------------------------------------

// renewal is a live answer a batch renewer keeps for a token: until its deadline, the renewer's
// send of the call that answered it plus the answer's validity (or, under the receipt-validity
// control, the answer's arrival plus it).
type renewal struct {
	until time.Time
}

// ledger is the live answers one edge holds for its tokens, which every renewer of that edge
// applies its answers to, so a token one renewer takes over keeps the deadline the other installed:
// lapses counts each answer that arrived at or after the deadline its token's previous answer had
// installed, a holder that lost its token for a moment, over the ledger's whole life; each call
// counts its own (renewOutcome.late).
type ledger struct {
	mu     sync.Mutex
	kept   map[string]renewal
	lapses int
}

func newLedger() *ledger { return &ledger{kept: map[string]renewal{}} }

// lapsed is how many lapses the ledger has counted over its whole life.
func (l *ledger) lapsed() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lapses
}

// unheld is how many of tokens the ledger holds no live answer for at at: none kept, or one whose
// deadline is not after at.
func (l *ledger) unheld(tokens []string, at time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, token := range tokens {
		if kept, ok := l.kept[token]; !ok || !at.Before(kept.until) {
			n++
		}
	}
	return n
}

// renewer renews its tokens through POST /v1/oauth/introspect/batch as the listed dispatch caller,
// one call for all of them, and keeps each live answer in its ledger until its own send of that
// call plus the answer's valid_for (ciphertoken.ValidFor), on its monotonic clock: the rule an
// edge renewer follows. A position's refusal drops its token at once; an
// error at a position, or a failed call, keeps what it holds until its own deadline.
type renewer struct {
	base, bearer string
	client       *http.Client
	ledger       *ledger

	mu     sync.Mutex
	tokens []string
}

func newRenewer(base, bearer string, transport *holderTransport, tokens []string, held *ledger) *renewer {
	return &renewer{base: base, bearer: bearer, client: &http.Client{Timeout: 30 * time.Second, Transport: transport},
		tokens: tokens, ledger: held}
}

// hold replaces the tokens the renewer renews.
func (b *renewer) hold(tokens []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokens = tokens
}

// renewOutcome is one renewer call: its send, the HTTP status (0 for a call that got none), how
// many positions it named and how many of them were live, and its error; its round trip, from the
// transport's send to the broker's whole answer read, and how long the transport then held the
// answer (callTiming); the earliest deadline its positions' previous answers had installed (zero
// for none), the hold point it was held until where it was held, whether its round trip alone had
// already passed that point (held 0), and when its answers were applied; and how many positions
// arrived at or after the deadline their token's previous answer had installed, with the largest
// such lateness.
type renewOutcome struct {
	sent            time.Time
	status          int
	positions       int
	live            int
	err             error
	roundTrip       time.Duration
	beforeTransport time.Duration
	afterBody       time.Duration
	held            time.Duration
	deadline        time.Time
	holdPoint       time.Time
	holdPassed      bool
	arrived         time.Time
	late            int
	lateness        time.Duration
}

// renew makes one call and applies its answers. With holdBelow above 0 the call's answer is held,
// once the transport has read it whole, until holdBelow before the earliest deadline its
// positions' previous answers installed (the hold point), and never past that point: a call whose
// round trip alone has reached it is held 0 (holdPassed). A call none of whose positions holds a
// previous answer is not held.
func (b *renewer) renew(ctx context.Context, holdBelow time.Duration) renewOutcome {
	b.mu.Lock()
	tokens := b.tokens
	b.mu.Unlock()
	out := renewOutcome{positions: len(tokens)}
	b.ledger.mu.Lock()
	for _, token := range tokens {
		if kept, ok := b.ledger.kept[token]; ok && (out.deadline.IsZero() || kept.until.Before(out.deadline)) {
			out.deadline = kept.until
		}
	}
	b.ledger.mu.Unlock()
	body, err := json.Marshal(oauthwire.IntrospectionBatchRequest{Tokens: tokens})
	if err != nil {
		out.err = err
		return out
	}
	timing := &callTiming{tokens: tokens}
	if holdBelow > 0 && !out.deadline.IsZero() {
		out.holdPoint = out.deadline.Add(-holdBelow)
		timing.holdUntil = out.holdPoint
	}
	request, err := http.NewRequestWithContext(context.WithValue(ctx, callTimingKey{}, timing), http.MethodPost, b.base+batchPath, bytes.NewReader(body))
	if err != nil {
		out.err = err
		return out
	}
	request.Header.Set("Authorization", "Bearer "+b.bearer)
	request.Header.Set("Content-Type", "application/json")
	// The renewer's own send, from which each answer's validity counts, so the time the answer
	// takes to arrive is spent from it.
	sent := time.Now()
	out.sent = sent
	response, err := b.client.Do(request)
	if err != nil {
		out.err = err
		return out
	}
	defer response.Body.Close()
	out.status = response.StatusCode
	if !timing.sent.IsZero() {
		out.roundTrip, out.held, out.holdPassed = timing.written.Sub(timing.sent), timing.held, timing.holdPassed
		out.beforeTransport = timing.sent.Sub(sent)
	}
	var read oauthwire.IntrospectionBatch
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&read) != nil || len(read.Results) != len(tokens) {
		out.err = fmt.Errorf("the batch call answered %d with %d results for %d tokens", response.StatusCode, len(read.Results), len(tokens))
		return out
	}
	arrived := time.Now()
	out.arrived = arrived
	if !timing.written.IsZero() {
		out.afterBody = arrived.Sub(timing.written)
	}
	from := sent
	if renewerValidity == "receipt" {
		from = arrived
	}
	b.ledger.mu.Lock()
	for i, item := range read.Results {
		token := tokens[i]
		switch {
		case item.Answer != nil && item.Answer.Active:
			validFor, err := ciphertoken.ValidFor(*item.Answer)
			if err != nil {
				delete(b.ledger.kept, token)
				continue
			}
			if previous, ok := b.ledger.kept[token]; ok && !arrived.Before(previous.until) {
				b.ledger.lapses++
				out.late++
				out.lateness = max(out.lateness, arrived.Sub(previous.until))
			}
			b.ledger.kept[token] = renewal{until: from.Add(validFor)}
			out.live++
		case item.Answer != nil:
			delete(b.ledger.kept, token)
		}
	}
	b.ledger.mu.Unlock()
	return out
}

// admits reports whether the renewer's ledger keeps a live answer for token now, and why not.
func (b *renewer) admits(token string) (bool, string) {
	b.ledger.mu.Lock()
	defer b.ledger.mu.Unlock()
	kept, ok := b.ledger.kept[token]
	switch {
	case !ok:
		return false, "the renewer keeps no live answer"
	case !time.Now().Before(kept.until):
		return false, "the renewer's answer ran out"
	}
	return true, ""
}

// renewerProbe is a prober of whether b keeps a live answer for token.
func renewerProbe(b *renewer, token string) *prober {
	return &prober{decide: func(context.Context) (bool, string) { return b.admits(token) }}
}

// errUnreachable reports whether err is the verifier's broker-unreachable outcome.
func errUnreachable(err error) bool { return errors.Is(err, ciphertoken.ErrBrokerUnreachable) }
