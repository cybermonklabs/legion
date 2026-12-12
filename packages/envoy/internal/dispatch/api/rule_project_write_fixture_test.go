//go:build !race

package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ruleProjectWriteFixture struct {
	options     testServerOptions
	tour        routeTour
	database    *store.Store
	databaseURL string
}

func newRuleProjectWriteFixture(t *testing.T, private bool) *ruleProjectWriteFixture {
	t.Helper()
	fakeURL, listener := newFakeListener(t, nil, nil)
	github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
	secrets := newTourSecretsBroker(t)
	broker := ciphertokentest.NewStubBroker(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := newServiceTokenIssuer(t)
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: `{"body":"Which way does the tour go?","options":[],"multiple":false}`}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"tour","meaning":"The way the tour goes.","links":[]}]}`}},
	)
	stream := agentstream.NewMemory()
	stream.SetInterrupt(interruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	f := &ruleProjectWriteFixture{database: storetest.Open(t)}
	parsed, err := url.Parse(f.database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	f.databaseURL = testdb.DatabaseURL(*parsed, "postgres")
	f.options = testServerOptions{testHooks: true, envoyURL: tourDeliveryListener(t, fakeURL),
		app:           &auth.AppConfig{ClientID: "Iv1.tour", PEM: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.serve}), agentSecretsURL: secrets.server.URL,
		brokerTokens: stubBrokerTokens(t, broker), admins: []string{rlsOwner}, oidc: issuer.verifier(t), accessAccounts: []string{serviceTokenSubject},
		agentStream: stream, rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
		dashboardAssets: holdingSourceMap(tourSourceMap)}
	f.tour = routeTour{listener: listener, github: github, secrets: secrets, brokerTokens: broker, agentStream: stream, rewriteModel: stand, accessToken: issuer.mint(t, serviceTokenAudience)}
	func(seed *testing.T) {
		drain := testcleanup.Scope(seed)
		defer drain()
		lifetime, cancel := context.WithCancel(seed.Context())
		defer cancel()
		tour := f.open(seed, f.database, lifetime)
		tour.personToken = personalTokenOwnedBy(seed, f.database, rlsOwner, model.ScopePerson)
		tour.scopelessToken = personalTokenOwnedBy(seed, f.database, rlsOwner)
		seedRLSPeople(seed, f.database)
		for _, project := range []string{"COMPARE", "OTHER"} {
			answer := dispatchRequest(seed, tour.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}, rlsOwner)
			if answer.Code != 201 {
				seed.Fatal(answer.Body.String())
			}
		}
		if answer := dispatchRequest(seed, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "OTHER", "title": "A source outside the compared project", "force": true}, rlsOwner); answer.Code != 201 {
			seed.Fatal(answer.Body.String())
		}
		listOnProject(seed, f.database, "COMPARE", "group", rlsGroup)
		listOnProject(seed, f.database, "COMPARE", "person", rlsListed)
		issue := createdIssue(seed, "seed the common copied-project source", dispatchRequest(seed, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "COMPARE", "title": "A source retained through every write phase", "spec": "# Spec\n\n:::requirement{#retained}\nThe source stays available.\n:::\n", "force": true}, rlsOwner))
		createThreadComment(seed, tour.handler, issue.Key, map[string]any{"body": "A comment cites dispatch://" + issue.Key + "/spec#retained."}, rlsOwner)
		if private {
			makeRLSPrivate(seed, f.database, tour.served.deps.Events, "OTHER")
		}
		sweep := &actorSweep{routeTour: tour, refused: &refusedStatements{}, project: "COMPARE", owner: rlsGrouped}
		sweep.tie(seed, tourRecipient, "COMPARE")
		awaitQuietDatabase(seed, f.database, false)
		f.tour.personToken, f.tour.scopelessToken = tour.personToken, tour.scopelessToken
		ruleProjectComparisonExec(seed, f.database.Pool, `update agent_tokens set last_used_at=now()+interval '1 day' where owner=$1`, rlsOwner)
	}(t)
	if t.Failed() {
		t.Fatal("the write's seeded state could not be made")
	}
	f.database.Pool.Close()
	admin, err := pgx.Connect(t.Context(), f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	templateName := f.database.Pool.Config().ConnConfig.Database
	testwait.Until(t, "write fixture template backends to exit", func() (int, bool) {
		var active int
		if err := admin.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname=$1`, templateName).Scan(&active); err != nil {
			t.Fatal(err)
		}
		return active, active == 0
	})
	return f
}

func (f *ruleProjectWriteFixture) open(t *testing.T, database *store.Store, lifetime context.Context) *routeTour {
	t.Helper()
	options := f.options
	options.store, options.lifetime = database, lifetime
	handler, _, _, served := newRegisteredTestServer(t, options)
	tour := f.tour
	tour.handler, tour.database, tour.served = handler, database, served
	tour.routes = map[string]apiRoute{}
	for _, route := range served.routes() {
		tour.routes[route.Method+" "+route.Pattern] = route
	}
	return &tour
}

func (f *ruleProjectWriteFixture) clone(t *testing.T, owner *testing.T) *routeTour {
	t.Helper()
	url := testdb.DatabaseOn(owner, f.databaseURL, f.database.Pool.Config().ConnConfig.Database, "rule_project_write")
	database, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, database.Pool.Close)
	return f.open(t, database, t.Context())
}

func ruleProjectAssertCopiedWrites(t *testing.T, database *store.Store, tables []string) {
	t.Helper()
	for _, table := range tables {
		var expressions []string
		rows, err := database.Pool.Query(t.Context(), `select copy_name,expression from dispatch_rule_project_copy_plan($1)`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var column, expression string
			if err := rows.Scan(&column, &expression); err != nil {
				t.Fatal(err)
			}
			expressions = append(expressions, fmt.Sprintf("l.%s is distinct from (%s)", pgx.Identifier{column}.Sanitize(), expression))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		for _, expression := range expressions {
			var wrong int
			if err := database.Pool.QueryRow(t.Context(), "select count(*) from public."+pgx.Identifier{table}.Sanitize()+" l where "+expression).Scan(&wrong); err != nil {
				t.Fatal(err)
			}
			if wrong != 0 {
				t.Errorf("%s left %d copied values different from their sources", table, wrong)
			}
		}
	}
}

func (f *ruleProjectWriteFixture) reader(t *testing.T, name string) tourCaller {
	t.Helper()
	switch name {
	case "owner":
		return tourPerson(rlsOwner)
	case "full_member_on_no_list":
		return tourPerson(rlsMember)
	case "limited_member_by_group":
		return tourPerson(rlsGrouped)
	case "limited_member_listed":
		return tourPerson(rlsListed)
	case "limited_member_unlisted":
		return tourPerson(rlsUnlisted)
	case "personal_token":
		return tourBearer(f.tour.personToken)
	case "shared_token_without_a_party":
		return tourBearer("agent-token")
	case "broker_listing_private_project", "broker_listing_no_project":
		caller := newBrokerCaller(t)
		answer := personScopedTokenAnswer(caller.jkt)
		answer.Person = rlsMember
		if name == "broker_listing_private_project" {
			answer.Projects = []string{"OTHER"}
		}
		f.tour.brokerTokens.Says(name, answer)
		return tourCaller{Token: name, Broker: caller}
	default:
		t.Fatalf("unknown write reader %s", name)
		return tourCaller{}
	}
}
