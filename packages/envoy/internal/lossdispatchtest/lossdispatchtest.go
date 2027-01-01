// Package lossdispatchtest is Dispatch's end of a loss of access, for a test that joins it to the
// secrets broker: the routes that the broker asks, the writes of package access that take access away,
// and the sender of their notes, each as a deployment runs it, on a database of the test's own.
package lossdispatchtest

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access/lossnotes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/app"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cipher"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/dpopreplay"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	audience      = "dispatch"
	brokerAccount = "system:serviceaccount:agents:secrets-broker"
)

// Dispatch serves its routes at URL from New until the test ends, to a caller with Token, the broker's
// service-account token. It sends no note before SendTo. Tests that run at once can share it: SendTo and
// StopSending alone take one caller at a time.
type Dispatch struct {
	URL, Token string

	database    *store.Store
	events      *events.Broker
	routes      http.Handler
	ended       <-chan struct{}
	stopSending func()

	mu      sync.Mutex
	stopped bool
	held    map[string]*HeldAnswer
}

// TB is what the writes need of a test, which a program that is no test can give too.
type TB interface {
	Helper()
	Context() context.Context
	Fatalf(format string, args ...any)
}

// On is the writes alone, on the database of a Dispatch that runs elsewhere and sends its own notes.
func On(pool *pgxpool.Pool) *Dispatch {
	return &Dispatch{database: &store.Store{Pool: store.NewPool(pool)}, events: events.NewBroker(), stopSending: func() {}}
}

// New starts Dispatch without a sender, in a package that runs its tests through storetest.
func New(t testing.TB) *Dispatch {
	t.Helper()
	d := &Dispatch{
		database: storetest.Open(t), events: events.NewBroker(), ended: t.Context().Done(), stopSending: func() {},
		held: map[string]*HeldAnswer{},
	}
	issuer := oidctest.New(t)
	d.Token = issuer.Mint(t, issuer.PublishKey(t, "broker"), issuer.Claims(brokerAccount, audience))
	mux := http.NewServeMux()
	d.mount(t, mux, apiaccess.IdentityDepsInput{OIDC: oidc.NewVerifierSet([]oidc.NamedIssuer{{URL: issuer.URL()}}, audience)})
	d.routes = mux
	server := httptest.NewServer(d)
	testcleanup.Add(t, server.Close)
	testcleanup.Add(t, d.StopSending)
	d.URL = server.URL
	return d
}

func (d *Dispatch) mount(t testing.TB, mux *http.ServeMux, callers apiaccess.IdentityDepsInput) {
	t.Helper()
	nobody := identity.CookieIdentity{}
	documents := docs.New(docs.Deps{Events: d.events, Identity: nobody})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	deps, err := api.NewDeps(api.DepsInput{
		Store: d.database, Identity: nobody, Docs: documents, Events: d.events,
		IdentityDepsInput: callers,
		ProjectsDepsInput: apiaccess.ProjectsDepsInput{AccessAccounts: []core.ServiceSubject{{Subject: brokerAccount}}},
	})
	if err != nil {
		t.Fatalf("build the API's dependencies: %v", err)
	}
	testcleanup.Add(t, app.MountAPI(mux, t.Context(), deps).Wait)
}

// ServeTokensOf starts a second copy of Dispatch on the same database and answers its URL. The copy takes
// the access tokens of the broker at baseURL, which it asks with the account token in tokenFile. It counts
// by now how long an answer of the broker holds, and waits for the broker and for its own database until t
// gives up, so that a slow machine reads as neither of them out of order.
func (d *Dispatch) ServeTokensOf(t testing.TB, baseURL, tokenFile string, now func() time.Time) string {
	t.Helper()
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: baseURL, Account: ciphertoken.NewAccountToken(cipher.TokenFileSetting, tokenFile),
		Origins: []string{server.URL}, Replay: dpopreplay.NewArmedDPoPProofs(d.database.Pool, testwait.BoundArm(t)),
		Address: auth.ForwardedAddress, WaitArm: brokerArm(t), Now: now,
	})
	if err != nil {
		t.Fatalf("build the verifier of the broker's tokens: %v", err)
	}
	d.mount(t, mux, apiaccess.IdentityDepsInput{BrokerTokens: verifier})
	testcleanup.Add(t, server.Close)
	return server.URL
}

func brokerArm(t testing.TB) ciphertoken.WaitArm {
	return func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		end, bounded := testwait.GiveUpAt(t)
		if !bounded {
			return context.WithCancel(ctx)
		}
		if own := testwait.Now().Add(bound); own.After(end) {
			end = own
		}
		return context.WithDeadline(ctx, end)
	}
}

// ServeHTTP is the way into the routes: it drops each request while they are stopped, and keeps back an
// answer that a test holds.
func (d *Dispatch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	stopped, held := d.stopped, d.held[r.URL.RequestURI()]
	delete(d.held, r.URL.RequestURI())
	d.mu.Unlock()
	switch {
	case stopped:
		panic(http.ErrAbortHandler)
	case held == nil:
		d.routes.ServeHTTP(w, r)
		return
	}
	answer := httptest.NewRecorder()
	d.routes.ServeHTTP(answer, r)
	close(held.judged)
	select {
	case <-held.released:
	case <-d.ended:
		panic(http.ErrAbortHandler)
	}
	maps.Copy(w.Header(), answer.Header())
	w.WriteHeader(answer.Code)
	_, _ = w.Write(answer.Body.Bytes())
}

// StopRoutes ends each request that comes from now on without an answer, until StartRoutes.
func (d *Dispatch) StopRoutes() { d.setStopped(true) }

func (d *Dispatch) StartRoutes() { d.setStopped(false) }

func (d *Dispatch) setStopped(stopped bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopped = stopped
}

// HeldAnswer is one answer that Dispatch judges when it is asked and gives when it is released.
type HeldAnswer struct {
	judged, released chan struct{}
}

// HoldAnswer holds the next answer about the person: whether they see the project, or with no project what
// kind of member they are.
func (d *Dispatch) HoldAnswer(person, project string) *HeldAnswer {
	path := "/api/v2/access/person"
	if project != "" {
		path = "/api/v2/projects/" + project + "/membership"
	}
	held := &HeldAnswer{judged: make(chan struct{}), released: make(chan struct{})}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.held[path+"?"+url.Values{"person": {person}}.Encode()] = held
	return held
}

// AwaitJudged waits until Dispatch has judged the answer, so a loss from then on is not in it.
func (h *HeldAnswer) AwaitJudged(t testing.TB) {
	t.Helper()
	testwait.Receive(t, "Dispatch to judge the held answer", h.judged)
}

func (h *HeldAnswer) Release() { close(h.released) }

// SendTo runs the sender of the notes against the broker at baseURL alone, with the account token in
// tokenFile. It takes the place of the sender before.
func (d *Dispatch) SendTo(baseURL, tokenFile string) {
	d.StopSending()
	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { lossnotes.Run(ctx, d.database.Pool, cipher.New(baseURL, tokenFile), metrics.New()) })
	d.stopSending = func() {
		stop()
		running.Wait()
	}
}

// StopSending ends the sender. The notes without the broker's yes stay for the next one, so one that the
// broker took just before can come again.
func (d *Dispatch) StopSending() { d.stopSending() }

// AwaitTold waits until the broker has said yes to each note so far.
func (d *Dispatch) AwaitTold(t testing.TB) {
	t.Helper()
	testwait.Until(t, "the broker's yes to each note", func() (int, bool) {
		var left int
		if err := d.database.Pool.QueryRow(t.Context(), `select count(*) from access_losses`).Scan(&left); err != nil {
			t.Fatalf("count the notes: %v", err)
		}
		return left, left == 0
	})
}

// AddPeople makes each person a full member who has signed in.
func (d *Dispatch) AddPeople(t TB, people ...string) {
	t.Helper()
	recorded := peoplestore.NewPgPeopleStore(d.database.Pool, auth.SingleSigningKey("lossdispatchtest"), nil)
	for _, person := range people {
		if err := recorded.Record(t.Context(), person); err != nil {
			t.Fatalf("add %s: %v", person, err)
		}
	}
}

// AddProject makes a public project whose owner is a full member. A test that wants a private one calls
// MakePrivate next, as its owner does, and that writes a note.
func (d *Dispatch) AddProject(t TB, project, owner string) {
	t.Helper()
	d.write(t, "add "+project, func(ctx context.Context, tx pgx.Tx, by model.Actor) error {
		_, _, err := access.CreateProject(ctx, tx, d.events, access.NewProject{Key: project, Name: project, DefaultAssignee: owner}, by)
		return err
	})
}

// AddPerson puts a person on the project's list.
func (d *Dispatch) AddPerson(t TB, project, person string) {
	t.Helper()
	d.write(t, "add "+person+" to "+project, func(ctx context.Context, tx pgx.Tx, by model.Actor) error {
		_, _, err := access.AddPrincipal(ctx, tx, d.events, project, access.PrincipalPerson, person, by)
		return err
	})
}

// RemovePerson takes a person off the project's list. It answers the time just before the commit, as each
// loss below does, so a bound that a test counts from it is never too kind.
func (d *Dispatch) RemovePerson(t TB, project, person string) time.Time {
	t.Helper()
	return d.write(t, "take "+person+" off "+project, func(ctx context.Context, tx pgx.Tx, by model.Actor) error {
		_, _, err := access.RemovePrincipal(ctx, tx, d.events, project, access.PrincipalPerson, person, by)
		return err
	})
}

// SetOwner gives the project to another owner.
func (d *Dispatch) SetOwner(t TB, project, owner string) time.Time {
	t.Helper()
	return d.write(t, "give "+project+" to "+owner, func(ctx context.Context, tx pgx.Tx, by model.Actor) error {
		_, _, err := access.SetOwner(ctx, tx, d.events, project, owner, by)
		return err
	})
}

// MakePrivate turns the project private.
func (d *Dispatch) MakePrivate(t TB, project string) time.Time {
	t.Helper()
	return d.write(t, "turn "+project+" private", func(ctx context.Context, tx pgx.Tx, by model.Actor) error {
		_, _, err := access.SetVisibility(ctx, tx, d.events, project, model.ProjectPrivate, by)
		return err
	})
}

// Limit makes the person a limited member. Dispatch refuses that while a request can run without the row policies, so
// Limit turns row security on first, and writes again until the transactions from before the switch have ended.
func (d *Dispatch) Limit(t TB, person string) time.Time {
	t.Helper()
	storetest.TurnRowSecurityOn(t, d.database)
	var at time.Time
	var err error
	if waited := testwait.InHelper("Limit", "the transactions from before the switch to end", func() bool {
		at, err = d.commit(t, func(ctx context.Context, tx pgx.Tx, _ model.Actor) error {
			_, err := access.SetMemberKind(ctx, tx, person, model.MemberRestricted)
			return err
		})
		return !errors.Is(err, store.ErrRowSecurityNotReady)
	}); waited != nil || err != nil {
		t.Fatalf("limit %s: %v", person, errors.Join(waited, err))
	}
	return at
}

func (d *Dispatch) write(t TB, what string, write func(context.Context, pgx.Tx, model.Actor) error) time.Time {
	t.Helper()
	at, err := d.commit(t, write)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return at
}

func (d *Dispatch) commit(t TB, write func(context.Context, pgx.Tx, model.Actor) error) (at time.Time, err error) {
	err = pgx.BeginFunc(t.Context(), d.database.Pool, func(tx pgx.Tx) error {
		err := write(t.Context(), tx, model.Actor{Kind: "user", ID: "admin@example.com"})
		at = testwait.Now()
		return err
	})
	return at, err
}
