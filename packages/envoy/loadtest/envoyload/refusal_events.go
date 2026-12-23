package envoyload

// refusal_events.go is side B's refusal makers (COUNTERS.md, "Side B's event catalogue"): the
// event registration_refusal makes count refusals of the registration route (POST
// /v1/interests/subscribe) of the one cause it names, at the listener generation it names, and
// records each answer the listener gave, the evidence outside the program that
// envoy_registrations_refused_total{cause} is compared with. Each cause docs/architecture.md lists
// between the markers of its "Registration refusals" has one maker (refusalMakers,
// TestEveryRefusalCauseOfTheDocsHasAMaker), on one route:
//
//   - request: a registration whose shape the listener refuses (its method, Host, Content-Type,
//     body, credential, session id, port, delivery or topics);
//   - stand_in: a change of the broker stand-in's answer to a token the maker presents (an outage,
//     a revoked token, a held or lapsed membership, a token of no project the edge serves);
//   - reload: a reload of the authorization that refuses the listener's NATS user the subjects the
//     cause's read or write uses, put back once the maker's requests are answered;
//   - start: a registration at a listener generation the maker starts, before its /v1 gate opens;
//   - fault: a registration carrying the header refusalFaultHeader at a listener built with
//     envoyharnessrefusal (refusalBuildTag), whose cmd/listener/fault_refusal_<cause>.go plants the
//     cause, where no request, stand-in answer or reload reaches it from outside the process; the
//     maker refuses a listener of another build before it sends anything.
//
// A reload refuses every registration of the listener while it lasts, the run's own sessions'
// heartbeats among them, so a run sends the causes of that route to a listener no simulated
// session registers with (the edge listener, or a replica whose session_assignment share is 0).
// no_grant's reload also starts the listener's no-grant backoff, which refuses every registration
// there, no_grant, until it ends.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// registrationRefusalEvent is the event of refusal_events.go, recorded under
// events.registration_refusal.
const registrationRefusalEvent = "registration_refusal"

// refusalFaultHeader names, on a registration, the cause the refusal build's
// cmd/listener/fault_refusal_<cause>.go plants for that registration alone.
const refusalFaultHeader = "Envoy-Harness-Fault"

// refusalBuildTag is the build tag of the listener's refusal faults, a tag of its own: the tag
// envoyharnessfault (faultBuildTag) counts every frame received at its send.
const refusalBuildTag = "envoyharnessrefusal"

// refusalWrongBearer is the bearer the unauthorized maker presents: a value no listener of a run
// accepts.
const refusalWrongBearer = "refusal-wrong-bearer"

// The registration route and the routes a maker reaches beside it.
const (
	refusalSubscribePath   = "/v1/interests/subscribe"
	refusalRolesPath       = "/v1/roles/set"
	refusalUnsubscribePath = "/v1/interests/unsubscribe"
	refusalSessionsPath    = "/v1/sessions"
)

const (
	// refusalBodyLimit is the listener's /v1 body limit (cmd/listener's apiBodyLimit, 4 MiB).
	refusalBodyLimit = 4 << 20
	// refusalFilterBytes is the harness cluster's max_payload (nats/values.yaml): a session
	// consumer's filter past it is a create request the bus refuses as too large.
	refusalFilterBytes = 1 << 20
	// refusalTopicToken is the length of the long token in each topic of too_large, the length
	// cmd/listener's own test of a filter past the max payload uses (recordTestLongToken).
	refusalTopicToken = 3000
	// refusalRateLimitAttempts bounds the presentations rate_limited sends before it gives up.
	refusalRateLimitAttempts = 5000
	// refusalAnswerLimit bounds the bytes of an answer's body a record keeps.
	refusalAnswerLimit = 4096
	// refusalClaimSettle is how long edge_bus_unavailable lets the edge's copy of the role claims
	// take the claim it made before it registers at the edge.
	refusalClaimSettle = 2 * time.Second
	// refusalClientInstance is the client instance each registration a maker sends names.
	refusalClientInstance = "registration-refusal-maker"
)

// refusalIdentityTemplate is a live introspection answer the broker gave (TestCaptureTheBrokersIntrospectionAnswers):
// the template of each identity a maker gives the stand-in.
//
//go:embed testdata/introspection-active.json
var refusalIdentityTemplate []byte

// refusalRoute is how a maker makes its cause (the package comment).
type refusalRoute string

const (
	refusalByRequest refusalRoute = "request"
	refusalByStandIn refusalRoute = "stand_in"
	refusalByReload  refusalRoute = "reload"
	refusalAtStart   refusalRoute = "start"
	refusalByFault   refusalRoute = "fault"
)

// refusalRoutes are the routes, in the record's order.
var refusalRoutes = []refusalRoute{refusalByRequest, refusalByStandIn, refusalByReload, refusalAtStart, refusalByFault}

// RefusalActions is the optional extension of Sessions the refusal makers act through, as
// SessionConnections is the one the move events take: a driver that has none of it makes no
// refusal. workloadSessions, the load workload's driver, carries it.
type RefusalActions interface {
	// ListenerRequest sends the request build makes, given the base URL of the listener generation
	// instance and the run's API bearer, to that generation, and answers what it answered.
	ListenerRequest(ctx context.Context, instance string, build func(listenerURL, bearer string) (*http.Request, error)) (RefusalAnswer, error)
	// ChangeBrokerStandIn runs change on the run's broker stand-in, which changes its answers only
	// through the stand-in's exported methods.
	ChangeBrokerStandIn(change func(*BrokerStandIn) error) error
	// ReloadAuthorization reloads every server with change applied to the authorization in force,
	// waiting until each server has reloaded, and answers the authorization as it was before.
	ReloadAuthorization(ctx context.Context, change func(AuthClusterSpec) (AuthClusterSpec, error)) (AuthClusterSpec, error)
	// ListenerBuildTags is the build tags of the listener generation instance's recorded build.
	ListenerBuildTags(instance string) ([]string, error)
}

var _ RefusalActions = (*workloadSessions)(nil)

// ListenerBuildTags is RefusalActions' build of the load workload's listener generation instance:
// the tags of its program's recorded build.
func (s *workloadSessions) ListenerBuildTags(instance string) ([]string, error) {
	program, _, ok := s.work.generationOf(instance)
	if !ok {
		return nil, fmt.Errorf("registration_refusal: %s is no generation of the run", instance)
	}
	s.work.oc.Recorder.mu.Lock()
	results := slices.Clone(s.work.oc.Recorder.builds)
	s.work.oc.Recorder.mu.Unlock()
	i := slices.IndexFunc(results, func(r BuildResult) bool { return r.Program == program.Program })
	if i < 0 {
		return nil, fmt.Errorf("registration_refusal: %s runs no recorded build of %s", instance, program.Program)
	}
	return slices.Clone(results[i].Tags), nil
}

// ListenerRequest is RefusalActions' request on the load workload, sent as a session's own client
// sends it (sessionClient.ListenerRequest) to the generation's address in the run file, with the
// run's bearer: not_ready sends while the generation starts, before the workload holds its client.
func (s *workloadSessions) ListenerRequest(ctx context.Context, instance string, build func(listenerURL, bearer string) (*http.Request, error)) (RefusalAnswer, error) {
	for _, program := range s.work.oc.Run.Run.Programs {
		for _, generation := range program.Generations {
			if program.Program == programListener && generation.InstanceID == instance {
				client := &listenerclient.Client{URL: "http://" + generation.Address, Token: s.work.apiToken, HTTP: s.work.opts.HTTP}
				return sessionClient{client}.ListenerRequest(ctx, instance, build)
			}
		}
	}
	return RefusalAnswer{}, fmt.Errorf("registration_refusal: the run has no listener generation %s", instance)
}

// ChangeBrokerStandIn is RefusalActions' stand-in change on the load workload's stand-in.
func (s *workloadSessions) ChangeBrokerStandIn(change func(*BrokerStandIn) error) error {
	if s.work.broker == nil {
		return errors.New("registration_refusal: the run serves no broker stand-in")
	}
	return change(s.work.broker)
}

// ReloadAuthorization is RefusalActions' reload on the load workload: applyAuth, which waits for
// every server's reload.
func (s *workloadSessions) ReloadAuthorization(ctx context.Context, change func(AuthClusterSpec) (AuthClusterSpec, error)) (AuthClusterSpec, error) {
	before := s.work.auth
	next, err := change(before)
	if err != nil {
		return before, err
	}
	return before, s.work.applyAuth(ctx, next)
}

// RefusalAnswer is one answer a listener gave a maker's request: when it came, its status, its
// Retry-After and its body, cut at refusalAnswerLimit bytes. SessionID is the session the
// registration named, empty for one that named none.
type RefusalAnswer struct {
	At         time.Time `json:"at"`
	SessionID  string    `json:"session_id"`
	Status     int       `json:"status"`
	RetryAfter string    `json:"retry_after"`
	Body       string    `json:"body"`
}

// refusalMaker makes one cause: on its route, at an edge listener or another, waiting for the
// status the docs give the cause's answer. A fault maker's requests carry refusalFaultHeader.
type refusalMaker struct {
	cause  string
	route  refusalRoute
	edge   bool
	fault  bool
	status int
	make   func(ctx context.Context, r *refusalRun) error
}

// refusalRun is one registration_refusal event as its maker runs it.
type refusalRun struct {
	e        *EventContext
	act      RefusalActions
	maker    refusalMaker
	listener string
	project  string
	count    int
	params   map[string]any
	record   *EventRecord
	answers  []RefusalAnswer
	sessions int
}

func init() {
	RegisterEventMaker(registrationRefusalEvent, "event", makeRegistrationRefusal)
}

// makeRegistrationRefusal is the maker of registration_refusal: the cause's maker, count times.
func makeRegistrationRefusal(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	run := &refusalRun{e: e, record: &record, params: event.Params}
	defer func() {
		record.Fields["answers"] = run.answers
		record, err = finishEvent(e, record, err)
	}()
	cause := eventString(event.Params, "cause")
	maker, ok := refusalMakers[cause]
	if !ok {
		return record, fmt.Errorf("registration_refusal: no maker for the cause %q", cause)
	}
	run.maker = maker
	record.Fields["cause"], record.Fields["route"] = cause, string(maker.route)
	if run.listener = eventString(event.Params, "listener"); run.listener == "" {
		return record, errors.New("registration_refusal names no listener")
	}
	record.Fields["listener"] = run.listener
	// An edge cause is made for the project the run's edge serves: the workload's own project,
	// unless the event names another.
	if run.project = eventString(event.Params, "project"); run.project == "" {
		run.project = workloadProject
	}
	if run.count, err = eventCount(event.Params, "count", 1); err != nil {
		return record, err
	}
	if run.count == 0 {
		return record, errors.New("registration_refusal: count is 0")
	}
	if run.act, ok = e.Sessions.(RefusalActions); !ok {
		return record, fmt.Errorf("registration_refusal: the session driver %T has no RefusalActions extension", e.Sessions)
	}
	if maker.fault {
		tags, err := run.act.ListenerBuildTags(run.listener)
		if err != nil {
			return record, err
		}
		if !slices.Contains(tags, refusalBuildTag) {
			return record, fmt.Errorf("registration_refusal %s: listener %s runs a build with tags %v, without %s, the build of cmd/listener/fault_refusal_%s.go", cause, run.listener, tags, refusalBuildTag, cause)
		}
	}
	return record, maker.make(ctx, run)
}

// refusalRequest is one request a maker sends: its method, path, body and Content-Type (JSON
// where the body is not nil and contentType is empty), the credential that authorizes it, the
// Host it names ("" for the URL's) and the session its registration names.
type refusalRequest struct {
	method      string
	path        string
	body        []byte
	contentType string
	host        string
	credential  func(r *http.Request, listenerURL, bearer string) error
	session     string
}

// send sends req to the run's listener and keeps its answer.
func (r *refusalRun) send(ctx context.Context, req refusalRequest) (RefusalAnswer, error) {
	return r.sendTo(ctx, r.listener, req)
}

// sendTo sends req to the listener generation instance. A registration's answer is kept in the
// record; another route's answer is evidence of the maker's setup.
func (r *refusalRun) sendTo(ctx context.Context, instance string, req refusalRequest) (RefusalAnswer, error) {
	answer, err := r.act.ListenerRequest(ctx, instance, func(listenerURL, bearer string) (*http.Request, error) {
		var body io.Reader
		if req.body != nil {
			body = bytes.NewReader(req.body)
		}
		h, err := http.NewRequest(cmpOr(req.method, http.MethodPost), listenerURL+cmpOr(req.path, refusalSubscribePath), body)
		if err != nil {
			return nil, err
		}
		if req.body != nil {
			h.Header.Set("Content-Type", cmpOr(req.contentType, "application/json"))
		}
		if req.host != "" {
			h.Host = req.host
		}
		if r.maker.fault {
			h.Header.Set(refusalFaultHeader, r.maker.cause)
		}
		if req.credential != nil {
			if err := req.credential(h, listenerURL, bearer); err != nil {
				return nil, err
			}
		}
		return h, nil
	})
	if err != nil {
		return answer, fmt.Errorf("registration_refusal %s: %s %s at %s: %w", r.maker.cause, cmpOr(req.method, http.MethodPost), cmpOr(req.path, refusalSubscribePath), instance, err)
	}
	answer.SessionID = req.session
	if cmpOr(req.path, refusalSubscribePath) == refusalSubscribePath {
		r.answers = append(r.answers, answer)
	} else {
		r.e.evidence(r.record, "listener_setup_answer", map[string]any{"listener": instance, "path": req.path, "answer": answer})
	}
	return answer, nil
}

func cmpOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// refuse sends req and requires the maker's status.
func (r *refusalRun) refuse(ctx context.Context, req refusalRequest) error {
	answer, err := r.send(ctx, req)
	if err != nil {
		return err
	}
	if answer.Status != r.maker.status {
		return fmt.Errorf("registration_refusal %s: answered %d %s, want %d", r.maker.cause, answer.Status, answer.Body, r.maker.status)
	}
	return nil
}

// each runs one count times.
func (r *refusalRun) each(ctx context.Context, one func(context.Context) error) error {
	for range r.count {
		if err := one(ctx); err != nil {
			return err
		}
	}
	return nil
}

// session is a fresh session id, of no simulated session.
func (r *refusalRun) session() string {
	r.sessions++
	return fmt.Sprintf("refusal-%s-%d-%s", strings.ReplaceAll(r.maker.cause, "_", "-"), r.sessions, uuid.NewString()[:8])
}

// registration is the JSON of a registration of session that asks for its consumer, as a client
// registers, changed by each of change that is not nil.
func registration(session string, change ...func(*listenerwire.SubscribeRequest)) []byte {
	body := listenerwire.SubscribeRequest{SessionID: session, Topics: []string{}, Capabilities: []string{}, SelfSubscribed: true,
		ClientInstanceID: refusalClientInstance, Delivery: &listenerwire.SubscribeDelivery{Consumer: true}}
	for _, c := range change {
		if c != nil {
			c(&body)
		}
	}
	data, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return data
}

// noConsumer asks for no consumer: a registration at the edge listener that its earlier checks
// pass is refused not_requested rather than registering a consumer-delivery session there.
func noConsumer(body *listenerwire.SubscribeRequest) {
	body.Delivery = &listenerwire.SubscribeDelivery{}
}

// withBearer authorizes a request with the run's API bearer.
func withBearer(h *http.Request, _, bearer string) error {
	h.Header.Set("Authorization", "Bearer "+bearer)
	return nil
}

// refusalForwardedFor is the X-Forwarded-For line of a request the harness sends as the load
// balancer in front of a listener forwards one: a caller's address, then the balancer's own, the
// entry cmd/listener's forwardedCallerAddress reads the caller from being the second-to-last.
const refusalForwardedFor = "203.0.113.7, 127.0.0.1"

// withProxiedBearer authorizes a request with the run's API bearer, as withBearer does, and names
// its caller as the load balancer would (refusalForwardedFor).
func withProxiedBearer(h *http.Request, listenerURL, bearer string) error {
	h.Header.Set("X-Forwarded-For", refusalForwardedFor)
	return withBearer(h, listenerURL, bearer)
}

// withAuthorization authorizes a request with value as it is.
func withAuthorization(value string) func(*http.Request, string, string) error {
	return func(h *http.Request, _, _ string) error {
		h.Header.Set("Authorization", value)
		return nil
	}
}

// refusalIdentity is a broker token the maker gave the stand-in: the token, the session it acts as
// and the key its proofs are signed with.
type refusalIdentity struct {
	token, session string
	key            *ecdsa.PrivateKey
	answer         oauthwire.Introspection
}

// identity is a fresh token of a fresh session, which the stand-in answers live for projects, as
// change leaves it; it is the template's answer otherwise.
func (r *refusalRun) identity(projects []string, change func(*oauthwire.Introspection)) (refusalIdentity, error) {
	var template oauthwire.Introspection
	if err := json.Unmarshal(refusalIdentityTemplate, &template); err != nil {
		return refusalIdentity{}, err
	}
	key, err := proof.NewKey()
	if err != nil {
		return refusalIdentity{}, err
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return refusalIdentity{}, err
	}
	session := r.session()
	answer, err := IdentityAs(template, session, thumbprint, time.Now().Add(time.Hour))
	if err != nil {
		return refusalIdentity{}, err
	}
	if projects != nil {
		answer.Projects = slices.Clone(projects)
	}
	if change != nil {
		change(&answer)
	}
	id := refusalIdentity{token: "refusal-token-" + uuid.NewString(), session: session, key: key, answer: answer}
	if err := r.act.ChangeBrokerStandIn(func(b *BrokerStandIn) error { b.SetIdentity(id.token, answer); return nil }); err != nil {
		return refusalIdentity{}, err
	}
	r.e.evidence(r.record, "stand_in_identity", map[string]any{"session": session, "answer": answer})
	return id, nil
}

// withBroker presents id's token under the DPoP scheme with a proof signed by key, nil for id's
// own key.
func withBroker(id refusalIdentity, key *ecdsa.PrivateKey) func(*http.Request, string, string) error {
	if key == nil {
		key = id.key
	}
	return func(h *http.Request, listenerURL, _ string) error {
		signed, err := dpopproof.Sign(key, h.Method, listenerURL+h.URL.Path, "", dpopproof.TokenHash(id.token))
		if err != nil {
			return err
		}
		h.Header.Set("Authorization", "DPoP "+id.token)
		h.Header.Set("DPoP", signed)
		return nil
	}
}

// standIn runs change on the stand-in and records it as kind.
func (r *refusalRun) standIn(kind string, change func(*BrokerStandIn)) error {
	r.e.evidence(r.record, "stand_in_change", kind)
	return r.act.ChangeBrokerStandIn(func(b *BrokerStandIn) error { change(b); return nil })
}

// outage runs during with the stand-in out, and ends the outage whatever during returns.
func (r *refusalRun) outage(ctx context.Context, during func(context.Context) error) (err error) {
	if err := r.standIn("outage_start", func(b *BrokerStandIn) { b.SetOutage(true) }); err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, r.standIn("outage_end", func(b *BrokerStandIn) { b.SetOutage(false) }))
	}()
	return during(ctx)
}

// reload runs during with the authorization changed by refuse for the NATS user of the run's
// listener, and puts the authorization back whatever during returns.
func (r *refusalRun) reload(ctx context.Context, refuse func(AuthClusterSpec, string) (AuthClusterSpec, error), during func(context.Context) error) (err error) {
	var user string
	before, err := r.act.ReloadAuthorization(ctx, func(spec AuthClusterSpec) (AuthClusterSpec, error) {
		i := slices.IndexFunc(spec.Users, func(u AuthUserSpec) bool {
			return u.InstanceID == r.listener && (u.Program == ProgramListener || u.Program == ProgramEdge)
		})
		if i < 0 {
			return spec, fmt.Errorf("registration_refusal: no listener generation %s in the authorization", r.listener)
		}
		user = spec.Users[i].Name
		return refuse(spec, user)
	})
	if err != nil {
		return err
	}
	r.e.evidence(r.record, "authorization_reload", map[string]any{"user": user, "cause": r.maker.cause})
	defer func() {
		_, restoreErr := r.act.ReloadAuthorization(context.WithoutCancel(ctx), func(AuthClusterSpec) (AuthClusterSpec, error) { return before, nil })
		if restoreErr == nil {
			r.e.evidence(r.record, "authorization_restored", map[string]any{"user": user})
		}
		err = errors.Join(err, restoreErr)
	}()
	return during(ctx)
}

// denyPublish is the reload's change that refuses the user's publish to subjects.
func denyPublish(subjects ...string) func(AuthClusterSpec, string) (AuthClusterSpec, error) {
	return func(spec AuthClusterSpec, user string) (AuthClusterSpec, error) {
		return DenyPublishSubjects(spec, user, subjects...)
	}
}

// deleteSession deletes a session a refused registration left registered, as a client's stop
// does, and keeps the answer as evidence: whether the listener still holds it is no part of the
// cause the maker made.
func (r *refusalRun) deleteSession(ctx context.Context, instance, session string) error {
	path := refusalSessionsPath + "/" + url.PathEscape(session) + "?" + url.Values{"client_instance_id": {refusalClientInstance}}.Encode()
	_, err := r.sendTo(ctx, instance, refusalRequest{method: http.MethodDelete, path: path, credential: withBearer})
	return err
}

// identityToken is a token in the form of an identity token (header.payload.signature), signed by
// no issuer a listener reads.
func identityToken() string {
	part := func(v any) string {
		data, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(data)
	}
	return part(map[string]string{"alg": "RS256", "typ": "JWT"}) + "." +
		part(map[string]any{"iss": "https://issuer.refusal.invalid", "sub": "refusal", "aud": "envoy", "exp": time.Now().Add(time.Hour).Unix()}) + "." +
		base64.RawURLEncoding.EncodeToString([]byte("not a signature"))
}

// bearerRegistration is a maker that sends count registrations of fresh sessions under the run's
// API bearer, each changed by change.
func bearerRegistration(change ...func(*listenerwire.SubscribeRequest)) func(context.Context, *refusalRun) error {
	return func(ctx context.Context, r *refusalRun) error {
		return r.each(ctx, func(ctx context.Context) error {
			session := r.session()
			return r.refuse(ctx, refusalRequest{body: registration(session, change...), credential: withBearer, session: session})
		})
	}
}

// brokerRegistration is a maker that sends count registrations, each of a fresh identity's own
// session under its broker token, at the edge when edge is set.
func brokerRegistration(projects func(*refusalRun) []string, change func(*oauthwire.Introspection), body func(*listenerwire.SubscribeRequest)) func(context.Context, *refusalRun) error {
	return func(ctx context.Context, r *refusalRun) error {
		return r.each(ctx, func(ctx context.Context) error {
			id, err := r.identity(projects(r), change)
			if err != nil {
				return err
			}
			return r.refuse(ctx, refusalRequest{body: registration(id.session, body), credential: withBroker(id, nil), session: id.session})
		})
	}
}

// templateProjects keeps the template's projects; edgeProjects lists the project the run's edge
// listener serves.
func templateProjects(*refusalRun) []string { return nil }
func edgeProjects(r *refusalRun) []string   { return []string{r.project} }

// edgeBody is a registration at the edge listener that asks for no consumer.
func edgeBody(topics ...string) func(*listenerwire.SubscribeRequest) {
	return func(body *listenerwire.SubscribeRequest) {
		noConsumer(body)
		if topics != nil {
			body.Topics = topics
		}
	}
}

// reloadRegistration is a maker that sends count registrations under the run's API bearer while
// the reload refuse holds, deleting each session the refusal left registered where cleanup is set.
func reloadRegistration(refuse func(AuthClusterSpec, string) (AuthClusterSpec, error), cleanup bool) func(context.Context, *refusalRun) error {
	return func(ctx context.Context, r *refusalRun) error {
		var left []string
		err := r.reload(ctx, refuse, func(ctx context.Context) error {
			return r.each(ctx, func(ctx context.Context) error {
				session := r.session()
				left = append(left, session)
				return r.refuse(ctx, refusalRequest{body: registration(session), credential: withBearer, session: session})
			})
		})
		if cleanup {
			for _, session := range left {
				err = errors.Join(err, r.deleteSession(ctx, r.listener, session))
			}
		}
		return err
	}
}

// refusalMakers is the maker of each cause docs/architecture.md lists between the markers of
// "Registration refusals", by cause.
var refusalMakers = func() map[string]refusalMaker {
	makers := map[string]refusalMaker{}
	add := func(m refusalMaker) {
		if _, taken := makers[m.cause]; taken {
			panic("registration_refusal: two makers of " + m.cause)
		}
		makers[m.cause] = m
	}
	request := func(cause string, status int, make func(context.Context, *refusalRun) error) {
		add(refusalMaker{cause: cause, route: refusalByRequest, status: status, make: make})
	}
	fault := func(cause string, status int, edge bool, make func(context.Context, *refusalRun) error) {
		add(refusalMaker{cause: cause, route: refusalByFault, fault: true, edge: edge, status: status, make: make})
	}

	// The startup gate: a generation the maker starts, before its /v1 gate opens.
	add(refusalMaker{cause: "not_ready", route: refusalAtStart, status: http.StatusServiceUnavailable, make: makeNotReady})

	// The API auth middleware.
	request("host_not_allowed", http.StatusMisdirectedRequest, func(ctx context.Context, r *refusalRun) error {
		// Only a listener that takes no bearer checks the Host: the run names one whose build
		// settings set ENVOY_API_TOKEN empty.
		return r.each(ctx, func(ctx context.Context) error {
			session := r.session()
			return r.refuse(ctx, refusalRequest{body: registration(session), host: "refusal.invalid", session: session})
		})
	})
	request("content_type_not_json", http.StatusUnsupportedMediaType, func(ctx context.Context, r *refusalRun) error {
		return r.each(ctx, func(ctx context.Context) error {
			session := r.session()
			return r.refuse(ctx, refusalRequest{body: registration(session), contentType: "text/plain", credential: withBearer, session: session})
		})
	})
	fault("caller_address_missing", http.StatusBadRequest, true, func(ctx context.Context, r *refusalRun) error {
		// The fault reads the harness's loopback address as one of the load balancer's proxies,
		// and the request names no forwarded caller.
		return r.each(ctx, func(ctx context.Context) error {
			session := r.session()
			return r.refuse(ctx, refusalRequest{body: registration(session, edgeBody()), session: session})
		})
	})
	request("proxied_without_broker_token", http.StatusUnauthorized, func(ctx context.Context, r *refusalRun) error {
		// The run names a listener whose build settings put the harness's loopback address in
		// ENVOY_TRUSTED_PROXY_RANGES, so each request of the harness comes through a trusted proxy.
		// The request names its forwarded caller, so the proxy's check answers it rather than
		// caller_address_missing, and presents the run's bearer, which is no broker token.
		return r.each(ctx, func(ctx context.Context) error {
			session := r.session()
			return r.refuse(ctx, refusalRequest{body: registration(session), credential: withProxiedBearer, session: session})
		})
	})
	fault("tokens_opening", http.StatusServiceUnavailable, false, brokerRegistration(templateProjects, nil, nil))
	add(refusalMaker{cause: "broker_unreachable", route: refusalByStandIn, status: http.StatusServiceUnavailable, make: func(ctx context.Context, r *refusalRun) error {
		return r.each(ctx, func(ctx context.Context) error {
			id, err := r.identity(nil, nil)
			if err != nil {
				return err
			}
			return r.outage(ctx, func(ctx context.Context) error {
				return r.refuse(ctx, refusalRequest{body: registration(id.session), credential: withBroker(id, nil), session: id.session})
			})
		})
	}})
	request("rate_limited", http.StatusTooManyRequests, func(ctx context.Context, r *refusalRun) error {
		// Each presentation of a token the stand-in never gave spends one introspection of the
		// harness's address, answered 401 not active, until the address's bucket is empty.
		limited := 0
		for range refusalRateLimitAttempts {
			key, err := proof.NewKey()
			if err != nil {
				return err
			}
			session := r.session()
			id := refusalIdentity{token: "refusal-unknown-" + uuid.NewString(), session: session, key: key}
			answer, err := r.send(ctx, refusalRequest{body: registration(session), credential: withBroker(id, nil), session: session})
			if err != nil {
				return err
			}
			switch answer.Status {
			case http.StatusTooManyRequests:
				if limited++; limited == r.count {
					return nil
				}
			case http.StatusUnauthorized:
			default:
				return fmt.Errorf("registration_refusal rate_limited: an unknown token answered %d %s, want 401 or 429", answer.Status, answer.Body)
			}
		}
		return fmt.Errorf("registration_refusal rate_limited: %d presentations, %d answered 429, want %d", refusalRateLimitAttempts, limited, r.count)
	})
	add(refusalMaker{cause: "token_check_failed", route: refusalByReload, status: http.StatusServiceUnavailable, make: func(ctx context.Context, r *refusalRun) error {
		// A proof the listener cannot spend: its spent-proof bucket refuses the listener's write.
		return r.each(ctx, func(ctx context.Context) error {
			id, err := r.identity(nil, nil)
			if err != nil {
				return err
			}
			return r.reload(ctx, denyPublish("$KV."+bus.DPoPProofBucket+".>"), func(ctx context.Context) error {
				return r.refuse(ctx, refusalRequest{body: registration(id.session), credential: withBroker(id, nil), session: id.session})
			})
		})
	}})
	add(refusalMaker{cause: "token_not_active", route: refusalByStandIn, status: http.StatusUnauthorized, make: func(ctx context.Context, r *refusalRun) error {
		return r.each(ctx, func(ctx context.Context) error {
			id, err := r.identity(nil, nil)
			if err != nil {
				return err
			}
			if err := r.standIn("revoke", func(b *BrokerStandIn) { b.Revoke(id.token) }); err != nil {
				return err
			}
			return r.refuse(ctx, refusalRequest{body: registration(id.session), credential: withBroker(id, nil), session: id.session})
		})
	}})
	request("token_refused", http.StatusUnauthorized, func(ctx context.Context, r *refusalRun) error {
		// A live token whose proof another key signed.
		return r.each(ctx, func(ctx context.Context) error {
			id, err := r.identity(nil, nil)
			if err != nil {
				return err
			}
			other, err := proof.NewKey()
			if err != nil {
				return err
			}
			return r.refuse(ctx, refusalRequest{body: registration(id.session), credential: withBroker(id, other), session: id.session})
		})
	})
	add(refusalMaker{cause: "membership_held", route: refusalByStandIn, status: http.StatusUnauthorized,
		make: brokerRegistration(templateProjects, func(a *oauthwire.Introspection) { a.Held = true }, nil)})
	add(refusalMaker{cause: "membership_lapsed", route: refusalByStandIn, status: http.StatusServiceUnavailable,
		make: brokerRegistration(templateProjects, func(a *oauthwire.Introspection) {
			a.Held, a.NotHeldUntil = false, time.Now().Add(-time.Hour).Unix()
		}, nil)})
	add(refusalMaker{cause: "token_not_admitted", route: refusalByStandIn, edge: true, status: http.StatusForbidden,
		make: brokerRegistration(func(r *refusalRun) []string {
			// A project key the edge serves no project of.
			if r.project == "REFUSED" {
				return []string{"REFUSEDX"}
			}
			return []string{"REFUSED"}
		}, nil, edgeBody())})
	add(refusalMaker{cause: "edge_credential_refused", route: refusalByRequest, edge: true, status: http.StatusUnauthorized, make: bearerRegistration(edgeBody())})
	request("identity_issuer_unavailable", http.StatusServiceUnavailable, func(ctx context.Context, r *refusalRun) error {
		// The run names a listener whose build settings give it an identity issuer
		// (ENVOY_OIDC_ISSUER, ENVOY_OIDC_AUDIENCE) that no server of the run serves.
		return r.each(ctx, func(ctx context.Context) error {
			session := r.session()
			return r.refuse(ctx, refusalRequest{body: registration(session), credential: withAuthorization("Bearer " + identityToken()), session: session})
		})
	})
	fault("identity_token_refused", http.StatusUnauthorized, false, func(ctx context.Context, r *refusalRun) error {
		// The fault refuses the identity token of this registration as the verifier refuses one
		// it judged, at any listener that takes a bearer, before any issuer is read.
		return r.each(ctx, func(ctx context.Context) error {
			session := r.session()
			return r.refuse(ctx, refusalRequest{body: registration(session), credential: withAuthorization("Bearer " + identityToken()), session: session})
		})
	})
	request("unauthorized", http.StatusUnauthorized, func(ctx context.Context, r *refusalRun) error {
		return r.each(ctx, func(ctx context.Context) error {
			session := r.session()
			return r.refuse(ctx, refusalRequest{body: registration(session), credential: withAuthorization("Bearer " + refusalWrongBearer), session: session})
		})
	})

	// subscribeHandler and its body read.
	request("method", http.StatusMethodNotAllowed, func(ctx context.Context, r *refusalRun) error {
		return r.each(ctx, func(ctx context.Context) error {
			return r.refuse(ctx, refusalRequest{method: http.MethodGet, credential: withBearer})
		})
	})
	request("body_too_large", http.StatusRequestEntityTooLarge, func(ctx context.Context, r *refusalRun) error {
		return r.each(ctx, func(ctx context.Context) error {
			session := r.session()
			body := registration(session, func(b *listenerwire.SubscribeRequest) { b.Dir = strings.Repeat("d", refusalBodyLimit) })
			return r.refuse(ctx, refusalRequest{body: body, credential: withBearer, session: session})
		})
	})
	request("invalid_json", http.StatusBadRequest, func(ctx context.Context, r *refusalRun) error {
		return r.each(ctx, func(ctx context.Context) error {
			return r.refuse(ctx, refusalRequest{body: []byte("this registration is not JSON"), credential: withBearer})
		})
	})
	request("session_id_missing", http.StatusBadRequest, bearerRegistration(func(b *listenerwire.SubscribeRequest) { b.SessionID = "" }))
	request("session_not_bound", http.StatusForbidden, func(ctx context.Context, r *refusalRun) error {
		// A broker token that acts as one session, registering another.
		return r.each(ctx, func(ctx context.Context) error {
			id, err := r.identity(nil, nil)
			if err != nil {
				return err
			}
			other := r.session()
			return r.refuse(ctx, refusalRequest{body: registration(other), credential: withBroker(id, nil), session: other})
		})
	})
	request("port", http.StatusBadRequest, bearerRegistration(func(b *listenerwire.SubscribeRequest) { b.Port = 1 }))

	// The edge's hold of the registration's topics and its release of other projects' roles.
	add(refusalMaker{cause: "topic_not_in_project", route: refusalByRequest, edge: true, status: http.StatusForbidden,
		make: brokerRegistration(edgeProjects, nil, edgeBody(contracts.AgentTopicPrefix+"refusal-another-session"))})
	add(refusalMaker{cause: "repository_not_in_project", route: refusalByRequest, edge: true, status: http.StatusForbidden,
		make: brokerRegistration(edgeProjects, nil, edgeBody(contracts.GithubTopicPrefix+"refusal-owner.refusal-repository"))})
	add(refusalMaker{cause: "repositories_unknown", route: refusalByStandIn, edge: true, status: http.StatusServiceUnavailable, make: func(ctx context.Context, r *refusalRun) error {
		// The listener keeps the stand-in's live answer for the token once a request is admitted
		// on it, so with the stand-in out the token still passes and the repositories' read fails.
		return r.each(ctx, func(ctx context.Context) error {
			id, err := r.identity(edgeProjects(r), nil)
			if err != nil {
				return err
			}
			if _, err := r.send(ctx, refusalRequest{method: http.MethodGet, path: refusalSessionsPath, credential: withBroker(id, nil)}); err != nil {
				return err
			}
			return r.outage(ctx, func(ctx context.Context) error {
				body := registration(id.session, edgeBody(contracts.GithubTopicPrefix+"refusal-owner.refusal-repository"))
				return r.refuse(ctx, refusalRequest{body: body, credential: withBroker(id, nil), session: id.session})
			})
		})
	}})
	add(refusalMaker{cause: "known_record_unreadable", route: refusalByReload, status: http.StatusServiceUnavailable,
		make: reloadRegistration(RefuseKnownSessionRead, false)})
	add(refusalMaker{cause: "edge_bus_unavailable", route: refusalByReload, edge: true, status: http.StatusServiceUnavailable, make: makeEdgeBusUnavailable})
	fault("edge_release_failed", http.StatusServiceUnavailable, true, brokerRegistration(edgeProjects, nil, edgeBody()))

	// The session consumer's call.
	request("not_requested", http.StatusConflict, bearerRegistration(noConsumer))
	request("invalid_session_id", http.StatusConflict, func(ctx context.Context, r *refusalRun) error {
		return r.each(ctx, func(ctx context.Context) error {
			session := strings.Replace(r.session(), "-", ".", 1)
			return r.refuse(ctx, refusalRequest{body: registration(session), credential: withBearer, session: session})
		})
	})
	fault("consumer_error", http.StatusServiceUnavailable, false, bearerRegistration())
	add(refusalMaker{cause: "no_grant", route: refusalByReload, status: http.StatusServiceUnavailable,
		make: reloadRegistration(RefuseSessionConsumerCreate, false)})
	request("too_large", http.StatusRequestEntityTooLarge, bearerRegistration(func(b *listenerwire.SubscribeRequest) {
		// Topics whose filter passes the server's max_payload in a body within the listener's limit,
		// each long so that they are few: the listener weighs each pair of a filter's subjects
		// (bus.ReduceFilterSubjects), and tens of thousands of short topics outlast the client's
		// 10-second wait for the 413.
		token := strings.Repeat("x", refusalTopicToken)
		for n, size := 0, 0; size <= refusalFilterBytes+refusalFilterBytes/4; n++ {
			topic := fmt.Sprintf("notifications.load.refusal.too-large.%04d-%s", n, token)
			b.Topics, size = append(b.Topics, topic), size+len(topic)+1
		}
	}))
	fault("consumer_limit", http.StatusServiceUnavailable, false, bearerRegistration())

	// The registration's own store work and the known-session record's write.
	add(refusalMaker{cause: "registry_unavailable", route: refusalByReload, status: http.StatusServiceUnavailable,
		make: reloadRegistration(denyPublish("$KV."+bus.SessionBucket+".>"), true)})
	add(refusalMaker{cause: "store_unavailable", route: refusalByReload, status: http.StatusServiceUnavailable,
		make: reloadRegistration(RefuseInterestPut, true)})
	fault("interest_plan_conflict", http.StatusServiceUnavailable, false, bearerRegistration())
	fault("answer_unrecorded", http.StatusServiceUnavailable, false, func(ctx context.Context, r *refusalRun) error {
		// The record's write ran before the fault answered it lost, so the session stands.
		return r.each(ctx, func(ctx context.Context) error {
			session := r.session()
			err := r.refuse(ctx, refusalRequest{body: registration(session), credential: withBearer, session: session})
			return errors.Join(err, r.deleteSession(ctx, r.listener, session))
		})
	})
	add(refusalMaker{cause: "answer_store_error", route: refusalByReload, status: http.StatusServiceUnavailable,
		make: reloadRegistration(denyPublish("$KV."+bus.KnownSessionBucket+".>"), true)})
	return makers
}()

// makeNotReady is the maker of not_ready: it starts the generation the event names (listener)
// beside the live one of its machine (machine_id), registers there until its /v1 gate opens, then
// stops it once it is ready. The run's start returns only once the generation is ready, past its
// gate's opening, so the registrations go on while the start runs. Its registration names a port,
// so the answer that follows the gate's opening is a refusal too, never a session registered
// there. At least count answers must be the closed gate's.
func makeNotReady(ctx context.Context, r *refusalRun) error {
	machine := eventString(r.params, "machine_id")
	i := slices.IndexFunc(r.e.liveReplicas(), func(p ReplicaProcess) bool { return p.MachineID == machine })
	if machine == "" || i < 0 || r.e.ReplicaController == nil {
		return fmt.Errorf("registration_refusal not_ready: no live replica of machine %q to start %s beside", machine, r.listener)
	}
	type startResult struct {
		started ReplicaProcess
		err     error
	}
	starting := make(chan startResult, 1)
	go func(old ReplicaProcess) {
		started, err := r.e.ReplicaController.StartReplacement(ctx, old, r.listener)
		starting <- startResult{started, err}
	}(r.e.liveReplicas()[i])
	var start *startResult
	closed, deadline := 0, r.e.now().Add(r.e.bound())
	for {
		select {
		case s := <-starting:
			if s.err != nil {
				return s.err
			}
			start = &s
		default:
		}
		session := r.session()
		answer, err := r.send(ctx, refusalRequest{body: registration(session, func(b *listenerwire.SubscribeRequest) { b.Port = 1 }), credential: withBearer, session: session})
		switch {
		case err != nil && r.e.now().Before(deadline):
			// The generation does not listen yet.
			if err := r.e.sleep(ctx, 50*time.Millisecond); err != nil {
				return err
			}
			continue
		case err != nil:
			return err
		case answer.Status == r.maker.status && r.e.now().After(deadline):
			return fmt.Errorf("registration_refusal not_ready: %s's gate stayed closed past the settle bound", r.listener)
		case answer.Status == r.maker.status:
			closed++
			if err := r.e.sleep(ctx, 50*time.Millisecond); err != nil {
				return err
			}
			continue
		}
		break
	}
	if start == nil {
		select {
		case s := <-starting:
			if s.err != nil {
				return s.err
			}
			start = &s
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	started := start.started
	r.e.evidence(r.record, "replica_start", started)
	err := r.e.ReplicaController.WaitReady(ctx, started)
	if err == nil {
		err = r.e.ReplicaController.SIGTERM(ctx, started)
	}
	if err == nil {
		var wait ReplicaWaitResult
		wait, err = r.e.ReplicaController.Wait(ctx, started)
		r.e.evidence(r.record, "replica_wait", wait)
	}
	if err == nil && closed < r.count {
		err = fmt.Errorf("registration_refusal not_ready: %d answers of the closed gate before it opened, want %d", closed, r.count)
	}
	return err
}

// makeEdgeBusUnavailable is the maker of edge_bus_unavailable. The edge listener releases a
// registering session's claim of another project's role before it registers the session, so for
// each refusal a fresh identity's session registers and claims a role of no project (a role of the
// old form) at the listener the event names claim_listener, under the run's bearer; with the edge
// listener's writes of the role claims refused, its release is a publish the bus does not answer as
// a store answers. The session hands its role back and is deleted at claim_listener afterwards.
func makeEdgeBusUnavailable(ctx context.Context, r *refusalRun) error {
	claimAt := eventString(r.params, "claim_listener")
	if claimAt == "" {
		return errors.New("registration_refusal edge_bus_unavailable names no claim_listener to claim the role at")
	}
	return r.each(ctx, func(ctx context.Context) (err error) {
		id, err := r.identity(edgeProjects(r), nil)
		if err != nil {
			return err
		}
		role := "refusal-role-" + uuid.NewString()[:8]
		setup := []refusalRequest{
			{path: refusalSubscribePath, body: registration(id.session), credential: withBearer},
			{path: refusalRolesPath, body: mustJSON(listenerwire.RoleSetRequest{SessionID: id.session, Role: role, ClientInstanceID: refusalClientInstance}), credential: withBearer},
		}
		defer func() {
			unsubscribe := mustJSON(listenerwire.UnsubscribeRequest{SessionID: id.session, Topics: []string{contracts.RoleTopicPrefix + role}, ClientInstanceID: refusalClientInstance})
			_, releaseErr := r.sendTo(ctx, claimAt, refusalRequest{path: refusalUnsubscribePath, body: unsubscribe, credential: withBearer})
			err = errors.Join(err, releaseErr, r.deleteSession(ctx, claimAt, id.session))
		}()
		for _, req := range setup {
			// The setup's registration is a session of the run's other listener, not a refusal.
			answer, err := r.setup(ctx, claimAt, req)
			if err != nil {
				return err
			}
			if answer.Status/100 != 2 {
				return fmt.Errorf("registration_refusal edge_bus_unavailable: %s at %s answered %d %s", req.path, claimAt, answer.Status, answer.Body)
			}
		}
		if err := r.e.sleep(ctx, refusalClaimSettle); err != nil {
			return err
		}
		return r.reload(ctx, RefuseEdgeReleaseWrite, func(ctx context.Context) error {
			return r.refuse(ctx, refusalRequest{body: registration(id.session, edgeBody()), credential: withBroker(id, nil), session: id.session})
		})
	})
}

// setup sends req to instance as the maker's setup: its answer is evidence, never one of the
// record's refusals, whatever its route.
func (r *refusalRun) setup(ctx context.Context, instance string, req refusalRequest) (RefusalAnswer, error) {
	answer, err := r.act.ListenerRequest(ctx, instance, func(listenerURL, bearer string) (*http.Request, error) {
		h, err := http.NewRequest(http.MethodPost, listenerURL+req.path, bytes.NewReader(req.body))
		if err != nil {
			return nil, err
		}
		h.Header.Set("Content-Type", "application/json")
		return h, req.credential(h, listenerURL, bearer)
	})
	if err != nil {
		return answer, err
	}
	r.e.evidence(r.record, "listener_setup_answer", map[string]any{"listener": instance, "path": req.path, "answer": answer})
	return answer, nil
}

func mustJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}
