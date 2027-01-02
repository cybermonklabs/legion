package callers

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	// EnvBrokerURL names the secrets broker, and a listener takes broker tokens only where it is set.
	EnvBrokerURL = "ENVOY_AGENT_SECRETS_URL"
	// EnvBrokerAccountTokenFile names the file of the identity token that the listener calls the broker
	// with.
	EnvBrokerAccountTokenFile = "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"
	envBrokerGoogleAudience   = "ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE"
	// EnvPublicURL is the listener's own origin, which the DPoP proof of each broker token has to name.
	EnvPublicURL    = "ENVOY_PUBLIC_URL"
	envProofOrigins = "ENVOY_PROOF_ORIGINS"
)

// BrokerConfig names the broker and how the listener calls it. Exactly one of AccountTokenFile and
// GoogleAudience is set.
type BrokerConfig struct {
	BrokerURL        string
	AccountTokenFile string
	GoogleAudience   string
	// Origin is the listener's own origin, which a DPoP proof names.
	Origin string
	// ProofOrigins are further origins that a DPoP proof may name.
	ProofOrigins []string
}

func (c BrokerConfig) origins() []string {
	origins := []string{strings.TrimSuffix(c.Origin, "/")}
	for _, origin := range c.ProofOrigins {
		if !slices.ContainsFunc(origins, func(taken string) bool { return strings.EqualFold(taken, origin) }) {
			origins = append(origins, origin)
		}
	}
	return origins
}

func (c BrokerConfig) configured() bool { return c.BrokerURL != "" }

func (c BrokerConfig) account() ciphertoken.Account {
	if c.AccountTokenFile != "" {
		return ciphertoken.NewAccountToken(EnvBrokerAccountTokenFile, c.AccountTokenFile)
	}
	return ciphertoken.NewGoogleAccount(c.GoogleAudience)
}

func resolveListenerBrokerConfig(getenv func(string) string) (BrokerConfig, error) {
	config := BrokerConfig{
		BrokerURL:        strings.TrimSpace(getenv(EnvBrokerURL)),
		AccountTokenFile: strings.TrimSpace(getenv(EnvBrokerAccountTokenFile)),
		GoogleAudience:   strings.TrimSpace(getenv(envBrokerGoogleAudience)),
		Origin:           strings.TrimSpace(getenv(EnvPublicURL)),
	}
	proofOrigins := strings.TrimSpace(getenv(envProofOrigins))
	if config.BrokerURL == "" && config.AccountTokenFile == "" && config.GoogleAudience == "" && config.Origin == "" && proofOrigins == "" {
		return BrokerConfig{}, nil
	}
	if config.BrokerURL == "" {
		return BrokerConfig{}, fmt.Errorf("%s is required to take broker access tokens, which %s, %s, %s or %s asks for",
			EnvBrokerURL, EnvBrokerAccountTokenFile, envBrokerGoogleAudience, EnvPublicURL, envProofOrigins)
	}
	if err := cipheraddr.New(config.BrokerURL).RefuseProxiedLocalhost(EnvBrokerURL); err != nil {
		return BrokerConfig{}, err
	}
	if config.AccountTokenFile != "" && config.GoogleAudience != "" {
		return BrokerConfig{}, fmt.Errorf("%s and %s are two identities to call %s as; set one",
			EnvBrokerAccountTokenFile, envBrokerGoogleAudience, EnvBrokerURL)
	}
	if config.AccountTokenFile == "" && config.GoogleAudience == "" {
		return BrokerConfig{}, fmt.Errorf("%s or %s is required when %s is set: the broker resolves the calling service from the identity token each introspection presents",
			EnvBrokerAccountTokenFile, envBrokerGoogleAudience, EnvBrokerURL)
	}
	if config.Origin == "" {
		return BrokerConfig{}, fmt.Errorf("%s is required when %s is set: a DPoP proof's target URI is checked against this listener's own origin", EnvPublicURL, EnvBrokerURL)
	}
	var err error
	if config.ProofOrigins, err = proofOriginEntries(proofOrigins); err != nil {
		return BrokerConfig{}, err
	}
	return config, nil
}

func proofOriginEntries(value string) ([]string, error) {
	if value == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	origins := make([]string, 0, len(entries))
	for i, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("%s entry %d of %d is empty", envProofOrigins, i+1, len(entries))
		}
		parsed, err := url.Parse(entry)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
			parsed.Path != "" || parsed.User != nil || strings.ContainsAny(entry, "?#") {
			return nil, fmt.Errorf("%s entry %d of %d is %q (expected an origin: an absolute http(s) URL with no path, query, fragment or user)",
				envProofOrigins, i+1, len(entries), redact.URL(entry))
		}
		origins = append(origins, parsed.Scheme+"://"+parsed.Host)
	}
	return origins, nil
}

var errBrokerTokensStarting = errors.New("the listener is still opening the store this credential needs")

// Brokers checks the access tokens of one secrets broker. A nil Brokers takes none. Until
// Auth.OpenSpentProofs has returned, each token is answered 503.
type Brokers struct {
	config   BrokerConfig
	verifier atomic.Pointer[ciphertoken.Verifier]
	logger   *slog.Logger

	waitArm  ciphertoken.WaitArm
	proofs   *spentProofs
	replicas int
	options  []spentProofOption
}

// NewBrokers returns nil for a config that names no broker.
func NewBrokers(config BrokerConfig) *Brokers {
	if !config.configured() {
		return nil
	}
	return &Brokers{config: config}
}

const spentProofRequestWait = 10 * time.Second

type spentProofOption func(*spentProofOpts)

type spentProofOpts struct {
	requestWait time.Duration
	givesBack   bool
	http        *http.Client
}

func withSpentProofRequestWait(d time.Duration) spentProofOption {
	return func(o *spentProofOpts) {
		if d > 0 {
			o.requestWait = d
		}
	}
}

func withProofsGivenBack(givesBack bool) spentProofOption {
	return func(o *spentProofOpts) { o.givesBack = givesBack }
}

func spentProofHandle(kv bus.KeyValue, givesBack bool) (bus.KeyValue, error) {
	if !givesBack {
		return kv, nil
	}
	return kv.ReadingFromLeader()
}

func (b *Brokers) open(ctx context.Context, conn *nats.Conn, replicas int, options ...spentProofOption) error {
	if b == nil {
		return nil
	}
	kv, err := b.openProofs(ctx, conn, replicas, options...)
	if err != nil {
		return err
	}
	var opts spentProofOpts
	for _, o := range options {
		o(&opts)
	}
	httpClient := opts.http
	if httpClient == nil && b.waitArm != nil {
		httpClient = &http.Client{Transport: &http.Transport{}}
	}
	proofs := newSpentProofs(kv)
	if err := b.Serve(ciphertoken.Options{
		BrokerURL:           b.config.BrokerURL,
		Account:             b.config.account(),
		Origins:             b.config.origins(),
		Replay:              proofs,
		ServesDelegation:    true,
		AsksCurrentProjects: true,
		HTTP:                httpClient,
		WaitArm:             b.waitArm,
		Logger:              b.logger,
	}); err != nil {
		return err
	}
	b.proofs, b.replicas, b.options = proofs, replicas, options
	return nil
}

// Serve has the tokens checked as options say from now on. The callers whose rate is limited are told
// apart by the address that a trusted proxy forwards, whatever options.Address says.
func (b *Brokers) Serve(options ciphertoken.Options) error {
	options.Address = listenerSourceAddress
	verifier, err := ciphertoken.New(options)
	if err != nil {
		return fmt.Errorf("%s: %w", EnvBrokerURL, err)
	}
	b.verifier.Store(verifier)
	return nil
}

// OpenSpentProofs opens the bucket that holds the DPoP proofs already used, and starts to take broker
// tokens. Each request to NATS waits for requestWait, or 10 seconds where that is zero. It does
// nothing for a listener without a broker. After a reconnect the bucket needs Brokers.Reconnect.
func (a Auth) OpenSpentProofs(ctx context.Context, conn *nats.Conn, replicas int, requestWait time.Duration) error {
	return a.Brokers.open(ctx, conn, replicas, withSpentProofRequestWait(requestWait), withProofsGivenBack(len(a.TrustedProxies) > 0))
}

func (b *Brokers) openProofs(ctx context.Context, conn *nats.Conn, replicas int, options ...spentProofOption) (bus.KeyValue, error) {
	opts := spentProofOpts{requestWait: spentProofRequestWait}
	for _, o := range options {
		o(&opts)
	}
	js, err := bus.JetStreamOn(conn, nats.MaxWait(opts.requestWait))
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("%s needs JetStream for the spent-proof bucket %s: %w", EnvBrokerURL, bus.DPoPProofBucket, err)
	}
	kv, err := ensureSpentProofBucket(ctx, conn, js, replicas)
	if err != nil {
		return bus.KeyValue{}, fmt.Errorf("%s needs the spent-proof bucket %s, which this bus did not open: %w", EnvBrokerURL, bus.DPoPProofBucket, err)
	}
	if kv, err = spentProofHandle(kv, opts.givesBack); err != nil {
		return bus.KeyValue{}, fmt.Errorf("%s: the spent-proof bucket %s: %w", EnvBrokerURL, bus.DPoPProofBucket, err)
	}
	return kv, nil
}

// Reconnect moves the spent-proof bucket to conn and keeps what is known of each token. It comes after
// Auth.OpenSpentProofs.
func (b *Brokers) Reconnect(ctx context.Context, conn *nats.Conn) error {
	if b.proofs.handle.Load().Conn() == conn {
		return nil
	}
	kv, err := b.openProofs(ctx, conn, b.replicas, b.options...)
	if err != nil {
		return err
	}
	b.proofs.handle.Store(&kv)
	return nil
}

func ensureSpentProofBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, replicas int) (bus.KeyValue, error) {
	return bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{
		Bucket:   bus.DPoPProofBucket,
		TTL:      spentProofRetention,
		Storage:  nats.FileStorage,
		Replicas: replicas,
	})
}

func (b *Brokers) verify(r *http.Request) (ciphertoken.Verified, error) {
	verifier := b.verifier.Load()
	if verifier == nil {
		return ciphertoken.Verified{}, errBrokerTokensStarting
	}
	return verifier.VerifyHeld(r.Context(), r)
}

// ErrNoLongerAuthorized is the error of an admission whose token was revoked, held or changed since.
var ErrNoLongerAuthorized = errors.New("the broker credential no longer authorizes this wait")

func (b *Brokers) recheckWaitCredential(ctx context.Context, r *http.Request, admitted ciphertoken.Caller) error {
	verifier := b.verifier.Load()
	if verifier == nil {
		return errBrokerTokensStarting
	}
	current, err := verifier.RecheckCurrent(ctx, r, admitted.KeyThumbprint)
	if err != nil {
		if errors.Is(err, ciphertoken.ErrNotActive) || errors.Is(err, ciphertoken.ErrNotASession) ||
			errors.Is(err, ciphertoken.ErrKeyMismatch) || errors.Is(err, ciphertoken.ErrNotPresented) {
			return fmt.Errorf("%w: %w", ErrNoLongerAuthorized, err)
		}
		return err
	}
	if current.Held {
		return fmt.Errorf("%w: membership is held", ErrNoLongerAuthorized)
	}
	if !sameCheckWaitBrokerCaller(current, admitted) {
		return fmt.Errorf("%w: caller or rights changed", ErrNoLongerAuthorized)
	}
	return nil
}

func sameCheckWaitBrokerCaller(current, admitted ciphertoken.Caller) bool {
	if !slices.Equal(current.Projects, admitted.Projects) || !slices.Equal(current.Consented, admitted.Consented) {
		return false
	}
	current.Projects, admitted.Projects = nil, nil
	current.Consented, admitted.Consented = nil, nil
	for _, caller := range []*ciphertoken.Caller{&current, &admitted} {
		caller.NotHeldUntil, caller.ProjectsCheckedAt = time.Time{}, 0
	}
	return reflect.DeepEqual(current, admitted)
}

// RegisterMetrics registers the gauges of the broker tokens, and nothing for a nil Brokers.
func (b *Brokers) RegisterMetrics(met *metrics.Registry) {
	if b == nil {
		return
	}
	ciphertoken.RegisterGauges(met, "envoy_listener", "this listener", b.verifier.Load)
}

func (b *Brokers) retryAfter() int {
	if verifier := b.verifier.Load(); verifier != nil {
		return ratelimit.RetryAfterSeconds(verifier.RetryAfter())
	}
	return 1
}

func (b *Brokers) describe() string {
	if b == nil {
		return ""
	}
	identity := "google audience " + b.config.GoogleAudience
	if b.config.AccountTokenFile != "" {
		identity = "the projected token " + EnvBrokerAccountTokenFile + " names"
	}
	described := "broker tokens at " + redact.URL(b.config.BrokerURL) + " as " + identity
	if len(b.config.ProofOrigins) > 0 {
		described += ", their proofs naming " + EnvPublicURL + " or " + strings.Join(b.config.ProofOrigins, " or ")
	}
	return described
}

func listenerSourceAddress(r *http.Request) string {
	if address, ok := r.Context().Value(callerAddressKey{}).(string); ok {
		return address
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

const spentProofRetention = 2*ciphertoken.ProofClockSkew + ciphertoken.ProofLifespan + time.Minute

type spentProofs struct {
	handle atomic.Pointer[bus.KeyValue]
	clock  clock.Timeouts
}

func newSpentProofs(kv bus.KeyValue) *spentProofs {
	s := &spentProofs{}
	s.handle.Store(&kv)
	return s
}

const spentProofCreateBound = contracts.ListenerCallTimeout * 7 / 10

func (s *spentProofs) clk() clock.Timeouts {
	if s.clock == nil {
		return clock.Real()
	}
	return s.clock
}

func (s *spentProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	kv := *s.handle.Load()
	sum := sha256.Sum256([]byte(jti + "\x00" + htu))
	key := hex.EncodeToString(sum[:])
	ctx, cancel := clock.WithShownTimeout(s.clk(), ctx, spentProofCreateBound)
	defer cancel()
	revision, _, err := bus.BoundedOn(ctx, kv, func() (uint64, error) {
		return kv.CreateWithin(ctx, key, nil)
	})
	err = kv.ExpectedEmptyRefusal(key, err)
	if bus.IsCASConflict(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("record the spent DPoP proof in %s: %w", bus.DPoPProofBucket, err)
	}
	if spend, ok := ctx.Value(proofSpendKey{}).(*proofSpend); ok {
		*spend = proofSpend{kv: kv, key: key, revision: revision}
	}
	return false, nil
}

const proofReleaseBudget = time.Second

type proofSpend struct {
	kv       bus.KeyValue
	key      string
	revision uint64
}

type proofSpendKey struct{}

func withProofSpend(ctx context.Context, spend *proofSpend) context.Context {
	return context.WithValue(ctx, proofSpendKey{}, spend)
}

func (s *proofSpend) release(ctx context.Context) error {
	if s.key == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), proofReleaseBudget)
	defer cancel()
	_, _, err := bus.BoundedOn(ctx, s.kv, func() (struct{}, error) {
		return struct{}{}, s.kv.DeleteWithin(ctx, s.key, jetstream.LastRevision(s.revision))
	})
	s.key = ""
	return err
}

type proofReleasingWriter struct {
	http.ResponseWriter
	r       *http.Request
	spend   *proofSpend
	logger  *logging.Logger
	decided bool
}

func (w *proofReleasingWriter) WriteHeader(status int) {
	if !w.decided && status >= http.StatusOK {
		w.decided = true
		if status == http.StatusServiceUnavailable {
			if err := w.spend.release(w.r.Context()); err != nil {
				w.logger.Warn("listener: a 503 could not give its request's DPoP proof back; the load balancer's retry of it is refused as a replay",
					RequestPath(w.r),
					slog.String("error", err.Error()))
			}
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *proofReleasingWriter) Write(body []byte) (int, error) {
	w.decided = true
	return w.ResponseWriter.Write(body)
}

func (w *proofReleasingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.decided = true
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *proofReleasingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
