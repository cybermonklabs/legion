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
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/ratelimit"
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

// flight is one introspection the holder's transport carried: when it left, when the broker had
// answered it, when the answer went on to the holder, and what the answer said.
type flight struct {
	token     [32]byte
	sent      time.Time
	written   time.Time
	delivered time.Time
	status    int
	active    bool
	validFor  time.Duration
	hasValid  bool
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
// answers that in the broker's place. A batch call's tokens are read from its JSON body, a scalar
// introspection's from its form.
type holderTransport struct {
	base   http.RoundTripper
	delay  atomic.Int64
	inject func(tokens []string) fault

	mu      sync.Mutex
	holds   []*held
	tracked map[[32]byte]bool
	flights []flight
	status  map[int]int
	faulted int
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

// statuses is how many answers of each status the transport carried, and how many it faulted.
func (h *holderTransport) statuses() (map[int]int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	copied := make(map[int]int, len(h.status))
	for status, n := range h.status {
		copied[status] = n
	}
	return copied, h.faulted
}

// tokensOf reads the tokens a request carries, restoring its body.
func tokensOf(r *http.Request) []string {
	if r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	if r.URL.Path == batchPath {
		var read oauthwire.IntrospectionBatchRequest
		if json.Unmarshal(body, &read) == nil {
			return read.Tokens
		}
		return nil
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil
	}
	return form["token"]
}

func (h *holderTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	tokens := tokensOf(r)
	if h.inject != nil {
		switch h.inject(tokens) {
		case fault503:
			h.mu.Lock()
			h.faulted++
			h.status[http.StatusServiceUnavailable]++
			h.mu.Unlock()
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 Service Unavailable", Proto: "HTTP/1.1",
				ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(bytes.NewReader([]byte(`{"code":"INJECTED","error":"the control's injected 503"}`))), Request: r}, nil
		case faultHang:
			h.mu.Lock()
			h.faulted++
			h.mu.Unlock()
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
	answers := answersOf(r.URL.Path, response.StatusCode, body, len(tokens))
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
	delivered := time.Now()
	if len(recorded) > 0 {
		h.mu.Lock()
		for _, f := range recorded {
			f.delivered = delivered
			h.flights = append(h.flights, f)
		}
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
func newVerifier(base, accountToken string, transport *holderTransport, window time.Duration) (*ciphertoken.Verifier, error) {
	return ciphertoken.New(ciphertoken.Options{
		BrokerURL:    base,
		Account:      staticAccount(accountToken),
		Origins:      []string{holderOrigin},
		Replay:       &spentProofs{},
		Address:      func(*http.Request) string { return "127.0.0.1" },
		HTTP:         &http.Client{Timeout: window, Transport: transport},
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
	// answerSent is, for a batch renewer, the send of the call whose answer admitted the probe.
	answerSent time.Time
}

// prober asks a holder to admit one credential every 100 ms and keeps each decision.
type prober struct {
	decide func(ctx context.Context) (bool, string, time.Time)
	mu     sync.Mutex
	seen   []decision
}

// run probes every 100 ms until ctx ends.
func (p *prober) run(ctx context.Context, done *sync.WaitGroup) {
	defer done.Done()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		started := time.Now()
		admitted, why, answerSent := p.decide(ctx)
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		p.seen = append(p.seen, decision{started: started, decided: time.Now(), admitted: admitted, why: why, answerSent: answerSent})
		p.mu.Unlock()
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
	return append([]decision(nil), p.seen...)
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

// refusedSince reports whether a probe started at or after from was refused.
func (p *prober) refusedSince(from time.Time) bool {
	for _, d := range p.decisions() {
		if !d.admitted && !d.started.Before(from) {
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

// verifierProbe is a prober of v on token.
func verifierProbe(v *ciphertoken.Verifier, key *ecdsa.PrivateKey, token string) *prober {
	return &prober{decide: func(ctx context.Context) (bool, string, time.Time) {
		if _, err := verify(ctx, v, key, token); err != nil {
			return false, err.Error(), time.Time{}
		}
		return true, "", time.Time{}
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
	sent, until time.Time
}

// ledger is the live answers one edge holds for its tokens, which every renewer of that edge
// applies its answers to, so a token one renewer takes over keeps the deadline the other installed:
// lapses counts each answer that arrived at or after the deadline its token's previous answer had
// installed, a holder that lost its token for a moment.
type ledger struct {
	mu     sync.Mutex
	kept   map[string]renewal
	lapses int
}

func newLedger() *ledger { return &ledger{kept: map[string]renewal{}} }

// lapsed is how many lapses the ledger has counted, and how many of the tokens it holds had their
// deadline pass before at.
func (l *ledger) lapsed(tokens []string, at time.Time) (int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ended := 0
	for _, token := range tokens {
		if kept, ok := l.kept[token]; !ok || !at.Before(kept.until) {
			ended++
		}
	}
	return l.lapses, ended
}

// renewer renews its tokens through POST /v1/oauth/introspect/batch as the listed dispatch caller,
// one call for all of them, and keeps each live answer in its ledger until its own send of that
// call plus the answer's valid_for (ciphertoken.ValidFor), on its monotonic clock: the rule an
// edge renewer is held to (spec R1 and R3). A position's refusal drops its token at once; an
// error at a position, or a failed call, keeps what it holds until its own deadline. slow, where
// it is set, is the client of a call the run delays below its deadline.
type renewer struct {
	base, bearer string
	client, slow *http.Client
	ledger       *ledger

	mu      sync.Mutex
	tokens  []string
	calls   []time.Time
	applied int
	failed  int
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

// renew makes one call, through the slow client where slow is set, and applies its answers. It
// answers the call's send, the HTTP status (0 for a call that got none), how many positions the
// call named and how many of them were live.
func (b *renewer) renew(ctx context.Context, slow bool) (time.Time, int, int, int, error) {
	b.mu.Lock()
	tokens := b.tokens
	b.mu.Unlock()
	body, err := json.Marshal(oauthwire.IntrospectionBatchRequest{Tokens: tokens})
	if err != nil {
		return time.Time{}, 0, len(tokens), 0, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+batchPath, bytes.NewReader(body))
	if err != nil {
		return time.Time{}, 0, len(tokens), 0, err
	}
	request.Header.Set("Authorization", "Bearer "+b.bearer)
	request.Header.Set("Content-Type", "application/json")
	client := b.client
	if slow && b.slow != nil {
		client = b.slow
	}
	// The renewer's own send, from which each answer's validity counts, so the time the answer
	// takes to arrive is spent from it.
	sent := time.Now()
	b.mu.Lock()
	b.calls = append(b.calls, sent)
	b.mu.Unlock()
	response, err := client.Do(request)
	if err != nil {
		b.mu.Lock()
		b.failed++
		b.mu.Unlock()
		return sent, 0, len(tokens), 0, err
	}
	defer response.Body.Close()
	var read oauthwire.IntrospectionBatch
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&read) != nil || len(read.Results) != len(tokens) {
		b.mu.Lock()
		b.failed++
		b.mu.Unlock()
		return sent, response.StatusCode, len(tokens), 0, fmt.Errorf("the batch call answered %d with %d results for %d tokens", response.StatusCode, len(read.Results), len(tokens))
	}
	arrived := time.Now()
	from := sent
	if renewerValidity == "receipt" {
		from = arrived
	}
	live := 0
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
			}
			b.ledger.kept[token] = renewal{sent: sent, until: from.Add(validFor)}
			live++
		case item.Answer != nil:
			delete(b.ledger.kept, token)
		}
	}
	b.ledger.mu.Unlock()
	b.mu.Lock()
	b.applied++
	b.mu.Unlock()
	return sent, response.StatusCode, len(tokens), live, nil
}

// admits reports whether the renewer's ledger keeps a live answer for token now, and the send of
// the call that answered it.
func (b *renewer) admits(token string) (bool, string, time.Time) {
	b.ledger.mu.Lock()
	defer b.ledger.mu.Unlock()
	kept, ok := b.ledger.kept[token]
	switch {
	case !ok:
		return false, "the renewer keeps no live answer", time.Time{}
	case !time.Now().Before(kept.until):
		return false, "the renewer's answer ran out", kept.sent
	}
	return true, "", kept.sent
}

// lastCall is the send of the renewer's latest call.
func (b *renewer) lastCall() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.calls) == 0 {
		return time.Time{}
	}
	return b.calls[len(b.calls)-1]
}

// renewerProbe is a prober of whether b keeps a live answer for token.
func renewerProbe(b *renewer, token string) *prober {
	return &prober{decide: func(context.Context) (bool, string, time.Time) { return b.admits(token) }}
}

// errUnreachable reports whether err is the verifier's broker-unreachable outcome.
func errUnreachable(err error) bool { return errors.Is(err, ciphertoken.ErrBrokerUnreachable) }
