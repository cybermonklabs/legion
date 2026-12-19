package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/redirects"
)

// The Keeper's waits.
const (
	// firstRetry is the first wait after a refused request or an unusable served grant.
	firstRetry = 5 * time.Second
	// MaxRetry is the longest wait between two requests for a grant Cipher refused or has not
	// served (R13).
	MaxRetry = 5 * time.Minute
	// renewBefore is how long before a grant's end the Keeper asks again, or half of what the
	// grant had left when it was served where that is shorter.
	renewBefore = 5 * time.Minute
)

// Instance is the processor as its grant lines name it: its pod's name, which Kubernetes sets as
// its hostname (os.Hostname), and its process id (os.Getpid).
type Instance struct {
	Pod string
	PID int
}

// ThisInstance is this process's Instance.
func ThisInstance() Instance {
	pod, err := os.Hostname()
	if err != nil {
		pod = Unknown
	}
	return Instance{Pod: pod, PID: os.Getpid()}
}

// attr is the instance as a line's field.
func (i Instance) attr() slog.Attr {
	return slog.Group("instance", slog.String("pod", i.Pod), slog.Int("pid", i.PID))
}

// Cipher is the processor's route to Cipher's session routes: the broker's session client, the
// signer of the enrollment its pod made, that enrollment's id, which each grant line names, and the
// instance the lines name.
type Cipher struct {
	Session    *cipherclient.SessionClient
	Signer     cipherclient.Signer
	Enrollment string
	Instance   Instance
}

// EnrollmentID reads a rotating pod enrollment when the signer supplies one. Fixed enrollments
// keep their configured id, as sessions of a test broker do.
func (c *Cipher) EnrollmentID() string {
	if current, ok := c.Signer.(interface{ EnrollmentID() string }); ok {
		return current.EnrollmentID()
	}
	return c.Enrollment
}

// sessionTimeout bounds one call of the session routes, past the broker's longest held read of a
// pending request (20 seconds).
const sessionTimeout = time.Minute

// NewCipher is the route to the broker at broker for the enrollment signer signs as, whose id is
// enrollment: its session routes over a client of their own, which refuses redirects, since each
// call carries the session's proof, and bounds each call by sessionTimeout.
func NewCipher(broker cipheraddr.Address, signer cipherclient.Signer, enrollment string) *Cipher {
	client := redirects.Refused(&http.Client{Timeout: sessionTimeout})
	return &Cipher{Session: cipherclient.NewSessionClient(broker, client), Signer: signer, Enrollment: enrollment, Instance: ThisInstance()}
}

// Target is the repositories one grant names, "<owner>/<name>" each, all of Account's, sorted; the
// zero Target names none, as the App entry's grant does.
type Target struct {
	Account      string
	Repositories []string
}

// key is the target as one string, by which a grant's target is told from another's.
func (t Target) key() string { return t.Account + " " + strings.Join(t.Repositories, ",") }

// value is the target as a line writes it: its account and its repositories, or null for none.
func (t Target) value() any {
	if t.Account == "" && len(t.Repositories) == 0 {
		return nil
	}
	return map[string]any{"account": t.Account, "repositories": t.Repositories}
}

// KeeperConfig is the grant one loop waits on.
type KeeperConfig struct {
	// Cipher is the route to Cipher the grant is asked through.
	Cipher *Cipher
	// Entry is the profile entry asked for, and Target the repositories its grant names.
	Entry  string
	Target Target
	// Reason is the sentence each request carries.
	Reason string
	// Live reads the live grants, which names this Keeper's grant ended early where a read no
	// longer lists it before its stated end; nil reads none.
	Live *Live
	// Clock is the clock each wait is read on; the wall clock where nil.
	Clock clock.Clock
	// Logger takes the lines; slog.Default where nil.
	Logger *slog.Logger
	// Metrics counts each refusal; nil counts none.
	Metrics *Metrics
	// Uncovered is told the reason of each event that leaves the grant's repositories uncovered:
	// a refused request, a grant that ended with no new one, a call refused for a grant Cipher
	// ended or a successor Cipher answers as naming no live grant, and a grant a read no longer
	// lists before its end. Nil tells nobody.
	Uncovered func(reason string)
}

// Keeper is the grant one loop waits on (Run, Served), and the transport its calls go through
// (Transport).
type Keeper struct {
	config KeeperConfig
	served chan struct{}
	once   sync.Once
	// lifetime is the lifetime each request but a successor asks for: nil until Cipher refuses a
	// request naming a bound below the lifetime it asked for, and that bound from then on. Run
	// alone reads and sets it.
	lifetime *int

	mu sync.Mutex
	// held is the live grant with the transport its calls go through, nil where none is. One value
	// carries both, so a call, a serve and a drop each see a grant with its own transport.
	held *heldGrant
	// notify wakes Run when a grant is dropped outside it (end).
	notify chan struct{}
}

// heldGrant is a served grant as the Keeper holds it.
type heldGrant struct {
	grantID, requestID string
	// transport sends a call through Cipher's proxy under this grant; a call in flight when the
	// grant is replaced or dropped completes on it.
	transport http.RoundTripper
	// lifetime is the lifetime Cipher states for the grant's request, which each successor of it
	// asks for, since Cipher refuses a successor of any other; nil for a grant that lasts until the
	// session ends.
	lifetime *int
	// expiresAt is its end as Cipher's release states it, zero for a grant that lasts until the
	// session ends; renewAt is when the Keeper asks again before it, and renewed whether it has.
	expiresAt time.Time
	renewAt   time.Time
	renewed   bool
	// bounded is whether Cipher's bound on the entry's lifetime fell below the grant's, so that no
	// successor of it can be served: the Keeper asks for a grant of its own in its place.
	bounded bool
}

// NewKeeper is the Keeper config describes, not yet asking (Run).
func NewKeeper(config KeeperConfig) (*Keeper, error) {
	if config.Cipher == nil || config.Cipher.Session == nil || config.Cipher.Signer == nil {
		return nil, errors.New("intake github: a grant needs Cipher's session client and its signer")
	}
	if config.Entry == "" {
		return nil, errors.New("intake github: a grant needs its profile entry")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &Keeper{config: config, served: make(chan struct{}), notify: make(chan struct{}, 1)}, nil
}

// Transport is the transport of the live grant: each call goes through Cipher's proxy under it,
// none is sent while no grant is live (cipherclient.ErrNoGrant) or once the held grant's stated end
// has passed, and a call the proxy refuses for the grant ends that grant at once, so no later call
// goes through it. A call in flight across a new grant's serve completes on the grant it started
// with, and its refusal ends that grant alone.
func (k *Keeper) Transport() http.RoundTripper { return keeperTransport{k} }

type keeperTransport struct{ k *Keeper }

func (t keeperTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.k.dropEnded()
	held := t.k.current()
	if held == nil {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, cipherclient.ErrNoGrant
	}
	response, err := held.transport.RoundTrip(request)
	if errors.Is(err, cipherclient.ErrProxyRefusedGrant) {
		reason := ReasonRevoked
		if !held.expiresAt.IsZero() && !t.k.config.Clock.Now().Before(held.expiresAt) {
			reason = ReasonEnded
		}
		t.k.end(held.grantID, reason)
	}
	return response, err
}

// Served waits until the Keeper's first grant is served, or ctx ends.
func (k *Keeper) Served(ctx context.Context) error {
	select {
	case <-k.served:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Covered reports whether a grant is live: its repositories are covered while one is. Run drops a
// held grant at its stated end; a lookup between that end and the moment Run's timer fires drops it
// here too.
func (k *Keeper) Covered() bool {
	k.dropEnded()
	return k.current() != nil
}

func (k *Keeper) current() *heldGrant {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.held
}

// end drops the grant grantID names for reason where it is still the held grant, and wakes Run to
// ask again: its repositories are uncovered and no call goes through it from this moment, also
// while Run waits for the answer to a request.
func (k *Keeper) end(grantID, reason string) bool {
	if !k.drop(grantID, reason) {
		return false
	}
	select {
	case k.notify <- struct{}{}:
	default:
	}
	return true
}

// errEnded is a grant Cipher served whose stated end has already passed on the Keeper's clock.
var errEnded = errors.New("the served grant's stated end has passed")

// Run asks for the grant and keeps it until ctx ends. Each refused or unserved answer is counted
// and logged at ERROR once until a usable grant is served (refused); what follows decides only the
// next request and the held grant. Refused requests and unusable grants are asked again after a
// wait that doubles from firstRetry to MaxRetry. A refusal naming a lifetime bound below the
// lifetime asked for (GRANT_REQUIRES_LIFETIME's max_lifetime_seconds) is asked again at once
// within that bound, which each request but a successor asks for from then on; one naming no
// bound, or none below, waits. From the held grant's renewal moment to its end each request is its
// successor (next). A served grant's transport takes the place of the one before it, which is not
// revoked; the grant is asked again at once where it ended, was refused by the proxy or was named
// ended early. Cipher's decision refusing a renewal (decided) drops the held grant as refused at
// that answer. An answer that is no decision (an unreachable broker, a cut-off answer, a 5xx) or
// an unusable grant (counted and logged as an unserved answer, never as Cipher's decision) leaves
// the held grant in use until its end, which drops it also while a request waits for Cipher's
// answer, and so does a successor Cipher
// answers SUCCESSOR_NOT_LATER, which is asked again after the same wait, each ending before the
// replaced grant's end; after GRANT_NEVER_ENDS no successor of it is asked. A successor whose bound
// fell below the held grant's lifetime is asked again at once as a request of the Keeper's own,
// while the held grant stays in use, and one Cipher answers as naming no live grant (404
// NOT_FOUND) drops the held grant as revoked and is asked again at once the same way. Stopping
// clears coverage and transport without revoking the grant or reporting a refusal.
func (k *Keeper) Run(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if k.config.Live != nil {
		k.config.Live.track(k)
	}
	defer func() {
		k.mu.Lock()
		held := k.held
		k.held = nil
		k.mu.Unlock()
		if held != nil {
			retire(held.transport)
		}
		if k.config.Live != nil {
			k.config.Live.untrack(k)
		}
	}()
	retry := firstRetry
	logged := false
	for ctx.Err() == nil {
		k.dropEnded()
		ask, replaced := k.next()
		disarm := k.endWhileAsking()
		answer, err := k.ask(ctx, ask)
		disarm()
		if ctx.Err() != nil {
			return
		}
		// A due expiry callback may not have run before the answer arrived.
		k.dropEnded()
		if err != nil {
			k.refused(err, &logged)
			var bound *cipherclient.LifetimeBoundError
			var notLater *cipherclient.SuccessorNotLaterError
			var endless *cipherclient.GrantNeverEndsError
			wait := retry
			switch {
			case errors.As(err, &bound) && below(bound.MaxLifetimeSeconds, ask.LifetimeSeconds):
				seconds := bound.MaxLifetimeSeconds
				k.lifetime = &seconds
				if replaced != nil {
					k.mu.Lock()
					if k.held != nil && k.held.grantID == replaced.grantID {
						k.held.bounded = true
					}
					k.mu.Unlock()
				}
				continue
			case replaced != nil && unknownGrant(answer, err):
				k.drop(replaced.grantID, ReasonRevoked)
				continue
			case replaced != nil && errors.As(err, &endless):
				// Its renewal moment has passed (renewed), so waitHeld waits for its end alone.
				if k.waitHeld(ctx) {
					return
				}
				continue
			case replaced != nil && errors.As(err, &notLater):
				// Half of what is left ends each wait before the replaced grant's end, and leaves
				// time to ask again before it.
				wait = min(wait, notLater.ReplacedExpiresAt.Sub(k.config.Clock.Now())/2)
			case decided(err):
				if held := k.current(); held != nil {
					k.drop(held.grantID, ReasonRefused)
				}
			}
			if k.waitRetry(ctx, wait) {
				return
			}
			retry = min(2*retry, MaxRetry)
			continue
		}
		if err := k.serve(answer); err != nil {
			// Cipher served it, but it cannot be used: counted as unserved, not as Cipher's
			// decision, and the held grant stays in use until its end.
			k.config.Logger.Warn("intake grant: the served grant cannot be used; asked again", "entry", k.config.Entry, "grant_id", answer.GrantID, "error", err.Error())
			k.unserved(fmt.Errorf("the served grant %s cannot be used: %w", answer.GrantID, err), &logged)
			if k.waitRetry(ctx, retry) {
				return
			}
			retry = min(2*retry, MaxRetry)
			continue
		}
		retry, logged = firstRetry, false
		if k.waitHeld(ctx) {
			return
		}
	}
}

// next is the request the Keeper makes now and the held grant it replaces: from the held grant's
// renewal moment to its end, a successor naming it at its lifetime; otherwise, and for a held
// grant whose lifetime Cipher's bound fell below, a request of the Keeper's own at the lifetime it
// asks with, replacing none (nil).
func (k *Keeper) next() (cipherclient.GrantAsk, *heldGrant) {
	ask := cipherclient.GrantAsk{Entry: k.config.Entry, Targets: k.config.Target.Repositories, Reason: k.config.Reason, LifetimeSeconds: k.lifetime}
	now := k.config.Clock.Now()
	k.mu.Lock()
	held := k.held
	successor := held != nil && !held.bounded && !held.expiresAt.IsZero() && !now.Before(held.renewAt)
	k.mu.Unlock()
	if !successor {
		return ask, nil
	}
	grantID := held.grantID
	ask.Replaces, ask.LifetimeSeconds = &grantID, held.lifetime
	return ask, held
}

// below reports whether bound, the lifetime a refusal names, is below asked, the lifetime the
// request asked for: any bound is below none, which asked for the broker's own longest.
func below(bound int, asked *int) bool { return asked == nil || bound < *asked }

// unknownGrant reports whether err is Cipher's refusal of a successor request's create as naming
// no live grant of the session's own (404 NOT_FOUND): the replaced grant is unknown to Cipher,
// revoked or expired. A refusal once the create named its request (answer.RequestID) is not.
func unknownGrant(answer cipherclient.GrantAnswer, err error) bool {
	var refusal *cipherclient.APIError
	return answer.RequestID == "" && errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == "NOT_FOUND"
}

// decided reports whether err is Cipher's decision on the request: a refusal of its create the
// broker itself answered (it names its answer id; net/http's own refusals and any proxy's name
// none) with a 4xx status other than 408 and 429, which state no decision, or a request it decided
// and did not grant (*cipherclient.DeniedError). An unreachable broker, a cut-off answer and a 5xx
// are no decision.
func decided(err error) bool {
	var refusal *cipherclient.APIError
	if errors.As(err, &refusal) {
		return refusal.AnswerID != "" && refusal.Status >= 400 && refusal.Status < 500 && refusal.Status != http.StatusRequestTimeout && refusal.Status != http.StatusTooManyRequests
	}
	var denied *cipherclient.DeniedError
	return errors.As(err, &denied)
}

// ask is one request, its answer line written.
func (k *Keeper) ask(ctx context.Context, ask cipherclient.GrantAsk) (cipherclient.GrantAnswer, error) {
	correlation := id.New()
	answer, err := k.config.Cipher.Session.Grant(ctx, k.config.Cipher.Signer, ask)
	if ctx.Err() == nil {
		k.answerLine(ctx, correlation, ask, answer, err)
	}
	return answer, err
}

// refused is unserved for an answer that served no grant, and tells the repositories' reader they
// are uncovered where no grant is live.
func (k *Keeper) refused(err error, logged *bool) {
	k.unserved(err, logged)
	if k.current() == nil && k.config.Uncovered != nil {
		k.config.Uncovered(ReasonRefused)
	}
}

// unserved counts a refused or unusable answer and logs the first since the last usable grant was
// served at ERROR.
func (k *Keeper) unserved(err error, logged *bool) {
	if k.config.Metrics != nil {
		k.config.Metrics.grantRefusals.Inc([2]string{"entry", k.config.Entry})
	}
	if !*logged {
		k.config.Logger.Error("intake grant refused; the loops that need it wait, and it is asked again", "entry", k.config.Entry, "target", k.config.Target.key(), "error", err.Error())
		*logged = true
	}
}

// endWhileAsking drops the held grant at its stated end while a request waits for Cipher's answer,
// which can stay pending past that end, so the end is told when it comes rather than at a later
// lookup or serve. It returns the function that disarms it.
func (k *Keeper) endWhileAsking() (disarm func()) {
	held := k.current()
	if held == nil || held.expiresAt.IsZero() {
		return func() {}
	}
	timer := k.config.Clock.AfterFunc(max(held.expiresAt.Sub(k.config.Clock.Now()), 0), k.dropEnded)
	return func() { timer.Stop() }
}

// waitRetry waits wait, or until the live grant ends or is dropped, whichever comes first, and
// reports whether ctx ended. A grant still live past an undecided renewal stays in use until its
// end.
func (k *Keeper) waitRetry(ctx context.Context, wait time.Duration) bool {
	if held := k.current(); held != nil && !held.expiresAt.IsZero() {
		wait = min(wait, held.expiresAt.Sub(k.config.Clock.Now()))
	}
	timer := k.config.Clock.NewTimer(max(wait, 0))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return true
	case <-k.notify:
	case <-timer.C():
	}
	return false
}

// serve makes answer's grant the live one: the same grant again (a request answered by the grant
// it already holds) moves its end alone; a new one, a successor among them, takes the place of the
// one before it, which is not revoked, with no call failing for the swap.
func (k *Keeper) serve(answer cipherclient.GrantAnswer) error {
	now := k.config.Clock.Now()
	var expiresAt time.Time
	if answer.ExpiresAt != nil {
		expiresAt = *answer.ExpiresAt
	}
	if !expiresAt.IsZero() && !now.Before(expiresAt) {
		return errEnded
	}
	k.mu.Lock()
	if k.held != nil && k.held.grantID == answer.GrantID {
		held := *k.held
		held.expiresAt = expiresAt
		k.held = &held
		k.mu.Unlock()
		return nil
	}
	k.mu.Unlock()
	transport, err := cipherclient.AirlockTransport(answer.Release, k.config.Entry)
	if err != nil {
		return err
	}
	held := &heldGrant{grantID: answer.GrantID, requestID: answer.RequestID, transport: transport, lifetime: answer.LifetimeSeconds, expiresAt: expiresAt}
	if !expiresAt.IsZero() {
		held.renewAt = expiresAt.Add(-min(renewBefore, expiresAt.Sub(now)/2))
	}
	k.mu.Lock()
	replaced := k.held
	k.held = held
	k.mu.Unlock()
	if replaced != nil {
		retire(replaced.transport)
	}
	k.once.Do(func() { close(k.served) })
	if k.config.Live != nil {
		k.config.Live.servedGrant(answer.GrantID, answer.RequestID, k.config.Entry, k.config.Target)
	}
	return nil
}

// waitHeld waits until the Keeper asks again: at the held grant's renewal moment, before its end,
// once; at its end, once that moment has passed, where the request then answered the same grant
// (as Cipher answers an ordinary request while a grant of its names is live) or Cipher refused a
// successor of it GRANT_NEVER_ENDS; and at once where the grant was dropped (end). A grant that
// ended is dropped first. It reports whether ctx ended.
func (k *Keeper) waitHeld(ctx context.Context) bool {
	for {
		held := k.current()
		if held == nil {
			return false
		}
		if held.expiresAt.IsZero() {
			select {
			case <-ctx.Done():
				return true
			case <-k.notify:
				continue
			}
		}
		at := held.expiresAt
		if !held.renewed {
			at = held.renewAt
		}
		timer := k.config.Clock.NewTimer(at.Sub(k.config.Clock.Now()))
		select {
		case <-ctx.Done():
			timer.Stop()
			return true
		case <-k.notify:
			timer.Stop()
			continue
		case <-timer.C():
		}
		if !k.config.Clock.Now().Before(held.expiresAt) {
			k.drop(held.grantID, ReasonEnded)
			return false
		}
		k.mu.Lock()
		held.renewed = true
		k.mu.Unlock()
		return false
	}
}

// drop stops using the grant grantID names, where it is still the held grant, and reports whether
// it was: no call starts through it from now, its repositories are uncovered, and the event is
// told with its reason. Calls in flight on it complete.
func (k *Keeper) drop(grantID, reason string) bool {
	return k.dropWhere(reason, func(held *heldGrant) bool { return held.grantID == grantID })
}

// dropEnded drops the held grant where its stated end has passed on the Keeper's clock. The end is
// read under the lock that guards the held grant, so a grant served again with a later end is kept.
func (k *Keeper) dropEnded() {
	now := k.config.Clock.Now()
	k.dropWhere(ReasonEnded, func(held *heldGrant) bool { return !held.expiresAt.IsZero() && !now.Before(held.expiresAt) })
}

// dropWhere is drop of the held grant where match holds for it.
func (k *Keeper) dropWhere(reason string, match func(*heldGrant) bool) bool {
	k.mu.Lock()
	held := k.held
	if held == nil || !match(held) {
		k.mu.Unlock()
		return false
	}
	k.held = nil
	k.mu.Unlock()
	retire(held.transport)
	k.config.Logger.Warn("intake grant: no live grant; its repositories are uncovered and a new grant is asked for", "entry", k.config.Entry, "target", k.config.Target.key(), "grant_id", held.grantID, "reason", reason)
	if k.config.Uncovered != nil {
		k.config.Uncovered(reason)
	}
	return true
}

// retire closes the idle connections of a transport no new call starts on; a call in flight on it
// keeps its own connection.
func retire(transport http.RoundTripper) {
	if closer, ok := transport.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// answerLine writes the answer line of one request: the instance, the profile, the enrollment, the
// target with its repositories, the correlation ids (correlation, the processor's own; Cipher's
// request id where it named one; the X-Broker-Answer-Id of each answer), the lifetime asked for,
// the grant it replaces (null for a request that names none), the answer's code, the bound a
// GRANT_REQUIRES_LIFETIME refusal names (max_lifetime_seconds, null for every other answer), and
// for a served grant its id, its end as Cipher's release states it and the lifetime Cipher states
// for its request; a refusal's line holds null for those three. It holds no credential: no
// placeholder, proxy password or value.
func (k *Keeper) answerLine(ctx context.Context, correlation string, ask cipherclient.GrantAsk, answer cipherclient.GrantAnswer, err error) {
	code := answer.State
	var refusal *cipherclient.APIError
	if errors.As(err, &refusal) && refusal.Code != "" {
		code = refusal.Code
	}
	if code == "" {
		code = Unknown
	}
	var requestID, grantID, expiresAt, granted any
	if answer.RequestID != "" {
		requestID = answer.RequestID
	}
	if err == nil {
		grantID = answer.GrantID
		if answer.ExpiresAt != nil {
			expiresAt = answer.ExpiresAt.UTC().Format(time.RFC3339Nano)
		}
		if answer.LifetimeSeconds != nil {
			granted = *answer.LifetimeSeconds
		}
	}
	var lifetime, replaces, most any
	if ask.LifetimeSeconds != nil {
		lifetime = *ask.LifetimeSeconds
	}
	if ask.Replaces != nil {
		replaces = *ask.Replaces
	}
	var bound *cipherclient.LifetimeBoundError
	if errors.As(err, &bound) {
		most = bound.MaxLifetimeSeconds
	}
	answerIDs := answer.AnswerIDs
	if answerIDs == nil {
		answerIDs = []string{}
	}
	attrs := []slog.Attr{
		slog.String("kind", KindAnswer),
		k.config.Cipher.Instance.attr(),
		slog.String("profile", k.config.Entry),
		slog.String("enrollment", k.config.Cipher.EnrollmentID()),
		slog.Any("target", k.config.Target.value()),
		slog.Group("correlation", slog.String("request", correlation), slog.Any("request_id", requestID), slog.Any("answer_ids", answerIDs)),
		slog.Any("lifetime_seconds", lifetime),
		slog.Any("replaces", replaces),
		slog.String("code", code),
		slog.Any("max_lifetime_seconds", most),
		slog.Any("grant_id", grantID),
		slog.Any("expires_at", expiresAt),
		slog.Any("grant_lifetime_seconds", granted),
	}
	level := slog.LevelInfo
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
		level = slog.LevelWarn
	}
	k.config.Logger.LogAttrs(ctx, level, GrantLine, attrs...)
}

// splitRepository is a covered repository's account and name, "<owner>/<name>", or false where it
// names no one repository.
func splitRepository(repository string) (account, name string, ok bool) {
	account, name, ok = strings.Cut(repository, "/")
	if !ok || account == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	return account, name, true
}

// targets is the read grants' targets of covered: for each account the installations name, its
// repositories, sorted and each once, in groups of at most cipherclient.MaxTargetRepositories, each
// a Target; and each account they do not name, sorted, which gets no request.
func targets(covered []string, installations map[string]string) (planned []Target, missing []string) {
	byAccount := map[string][]string{}
	for _, repository := range covered {
		account, name, ok := splitRepository(strings.TrimSpace(repository))
		if !ok {
			continue
		}
		account = strings.ToLower(account)
		byAccount[account] = append(byAccount[account], account+"/"+name)
	}
	known := map[string]bool{}
	for account := range installations {
		known[strings.ToLower(account)] = true
	}
	for _, account := range slices.Sorted(func(yield func(string) bool) {
		for account := range byAccount {
			if !yield(account) {
				return
			}
		}
	}) {
		if !known[account] {
			missing = append(missing, account)
			continue
		}
		repositories := slices.Compact(slices.Sorted(slices.Values(byAccount[account])))
		for chunk := range slices.Chunk(repositories, cipherclient.MaxTargetRepositories) {
			planned = append(planned, Target{Account: account, Repositories: slices.Clone(chunk)})
		}
	}
	return planned, missing
}
