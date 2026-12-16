package tokens_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/sjawhar/legion/github/gateway/budget"
	"github.com/sjawhar/legion/github/gateway/schema"
	"github.com/sjawhar/legion/github/gateway/tokens"
	"github.com/sjawhar/legion/github/internal/githubfake"
	"github.com/sjawhar/legion/github/internal/testpg/testdb"
)

var template testdb.Template

func TestMain(m *testing.M) {
	os.Exit(template.Main("gateway_tokens", schema.Apply, m.Run))
}

const (
	appID        = "1234"
	installation = 171
)

// start is the moment every test's clocks begin at.
var start = time.Date(2026, 12, 16, 18, 0, 0, 0, time.UTC)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: start} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

// recorder records each token request's body and can hold the first one back until a second
// arrives, so that two replicas that both mint are seen to.
type recorder struct {
	base   http.RoundTripper
	mu     sync.Mutex
	bodies []string
	gated  atomic.Bool
	mints  atomic.Int32
	second chan struct{}
	once   sync.Once
}

func newRecorder() *recorder {
	return &recorder{base: &http.Transport{}, second: make(chan struct{})}
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/access_tokens") {
		if req.Body != nil {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			r.mu.Lock()
			r.bodies = append(r.bodies, string(body))
			r.mu.Unlock()
		}
		if r.gated.Load() {
			if r.mints.Add(1) == 1 {
				select {
				case <-r.second:
				case <-time.After(2 * time.Second):
				}
			} else {
				r.once.Do(func() { close(r.second) })
			}
		}
	}
	return r.base.RoundTrip(req)
}

func (r *recorder) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.bodies)
}

type rig struct {
	fake  *githubfake.Server
	clock *clock
	seal  cipher.AEAD
	http  *recorder
}

func newRig(t *testing.T) *rig {
	t.Helper()
	fake := githubfake.Start(t, githubfake.WithAppID(appID))
	fake.SetInstallation(installation, "acme", map[string]string{"contents": "read", "pull_requests": "read", "metadata": "read"})
	fake.SetRepository("acme", "widgets", 42, true)
	fake.SetRepository("acme", "gadgets", 43, true)
	r := &rig{fake: fake, clock: newClock(), seal: newSeal(t), http: newRecorder()}
	fake.Now(r.clock.Now)
	return r
}

func newSeal(t *testing.T) cipher.AEAD {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	return aead
}

func (r *rig) config(pool *pgxpool.Pool) tokens.Config {
	return tokens.Config{
		AppID: appID, Key: r.fake.AppKey(), APIURL: r.fake.URL(), HTTP: &http.Client{Transport: r.http},
		Pool: pool, Seal: r.seal, Now: r.clock.Now,
	}
}

func replica(t *testing.T, cfg tokens.Config) *tokens.Tokens {
	t.Helper()
	tk, err := tokens.New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(tk.Close)
	return tk
}

func current(t *testing.T, tk *tokens.Tokens) tokens.Token {
	t.Helper()
	token, err := tk.Current(context.Background(), installation)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	return token
}

// minted is every installation token the fake minted for the installation.
func (r *rig) minted() []githubfake.Token {
	var out []githubfake.Token
	for _, token := range r.fake.Minted() {
		if token.Installation == installation {
			out = append(out, token)
		}
	}
	return out
}

func (r *rig) listings() int {
	n := 0
	for _, call := range r.fake.Calls() {
		if call.Method == http.MethodGet && call.Path == "/app/installations" {
			n++
		}
	}
	return n
}

func gauge(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			got := map[string]string{}
			for _, label := range metric.GetLabel() {
				got[label.GetName()] = label.GetValue()
			}
			if maps.Equal(got, labels) {
				if metric.Gauge != nil {
					return metric.Gauge.GetValue()
				}
				return metric.Counter.GetValue()
			}
		}
	}
	t.Fatalf("%s%v is not exported", name, labels)
	return 0
}

func concurrently(t *testing.T, replicas ...*tokens.Tokens) []tokens.Token {
	t.Helper()
	got := make([]tokens.Token, len(replicas))
	errs := make([]error, len(replicas))
	begin := make(chan struct{})
	var done sync.WaitGroup
	for i, tk := range replicas {
		done.Go(func() {
			<-begin
			got[i], errs[i] = tk.Current(context.Background(), installation)
		})
	}
	close(begin)
	done.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("Current: %v", err)
	}
	return got
}

func TestTwoReplicasShareOneTokenPerInstallation(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	url := template.Clone(t, "tokens_share")
	first, second := replica(t, r.config(testdb.Pool(t, url))), replica(t, r.config(testdb.Pool(t, url)))
	got := concurrently(t, first, second)
	if got[0] != got[1] || got[0].Generation != 1 {
		t.Fatalf("the replicas hold %+v and %+v, want one token at generation 1", got[0], got[1])
	}
	minted := r.minted()
	if len(minted) != 1 || minted[0].Value != got[0].Value {
		t.Fatalf("the fake minted %d tokens, want the one both replicas hold", len(minted))
	}
	if again := current(t, first); again != got[0] {
		t.Fatalf("a second Current answered %+v, want %+v", again, got[0])
	}
}

func TestRotationMintsOnceAndRaisesTheGeneration(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	url := template.Clone(t, "tokens_rotation")
	pool := testdb.Pool(t, url)
	first, second := replica(t, r.config(pool)), replica(t, r.config(testdb.Pool(t, url)))
	old := current(t, first)
	if got := current(t, second); got != old {
		t.Fatalf("the second replica holds %+v, want %+v", got, old)
	}

	ctx := context.Background()
	rows := []struct {
		installation, generation int64
		key                      string
		age                      string
	}{
		{installation, 1, "dies with generation 1", "0 days"},
		{installation, 0, "crosses tokens, used today", "1 day"},
		{installation, 0, "crosses tokens, unused for a week", "8 days"},
		{installation + 1, 1, "another installation's", "0 days"},
	}
	for _, row := range rows {
		if _, err := pool.Exec(ctx, `insert into gateway.validators (installation_id, generation, key, status, header, body, used_at)
			values ($1, $2, $3, 200, '{}', '', now() - $4::interval)`, row.installation, row.generation, []byte(row.key), row.age); err != nil {
			t.Fatal(err)
		}
	}

	r.http.gated.Store(true)
	r.clock.set(old.Expires.Add(-9 * time.Minute))
	got := concurrently(t, first, second)
	if got[0] != got[1] || got[0].Generation != 2 || got[0].Value == old.Value {
		t.Fatalf("after the rotation the replicas hold %+v and %+v, want one new token at generation 2", got[0], got[1])
	}
	if minted := r.minted(); len(minted) != 2 {
		t.Fatalf("the fake minted %d tokens, want 2: one at the start and one rotation", len(minted))
	}

	left, err := pool.Query(ctx, "select convert_from(key, 'UTF8') from gateway.validators order by 1")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := pgx.CollectRows(left, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"another installation's", "crosses tokens, used today"}; !slices.Equal(kept, want) {
		t.Fatalf("validators left after the rotation = %q, want %q", kept, want)
	}
}

func TestARotationNotifiesTheOtherReplica(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	url := template.Clone(t, "tokens_notify")
	pool := testdb.Pool(t, url)
	// The other replica's clock stays at the start, where its copy has an hour left: only the
	// notification can tell it the token changed.
	otherClock := newClock()
	cfg := r.config(testdb.Pool(t, url))
	cfg.Now = otherClock.Now
	rotating, other := replica(t, r.config(pool)), replica(t, cfg)
	old := current(t, rotating)
	if got := current(t, other); got != old {
		t.Fatalf("the other replica holds %+v, want %+v", got, old)
	}
	waitFor(t, "the other replica listens on gateway_token", func() bool {
		var listening int
		err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and query = 'listen gateway_token'`).Scan(&listening)
		return err == nil && listening == 2
	})

	r.clock.set(old.Expires.Add(-9 * time.Minute))
	rotated := current(t, rotating)
	if rotated.Generation != 2 {
		t.Fatalf("the rotating replica holds %+v, want generation 2", rotated)
	}
	waitFor(t, "the other replica holds the rotated token", func() bool { return current(t, other) == rotated })
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 10s for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTheSealedTokenIsNotInTheDatabase(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	url := template.Clone(t, "tokens_sealed")
	pool := testdb.Pool(t, url)
	token := current(t, replica(t, r.config(pool)))
	var row string
	if err := pool.QueryRow(context.Background(), "select t::text from gateway.installation_tokens t").Scan(&row); err != nil {
		t.Fatal(err)
	}
	for _, form := range []string{token.Value, hex.EncodeToString([]byte(token.Value))} {
		if strings.Contains(row, form) {
			t.Fatalf("the stored row holds the token's text: %s", row)
		}
	}
	cfg := r.config(testdb.Pool(t, url))
	cfg.Seal = newSeal(t)
	if got, err := replica(t, cfg).Current(context.Background(), installation); err == nil {
		t.Fatalf("a replica with another seal key read %+v, want an error", got)
	}
	if minted := r.minted(); len(minted) != 1 {
		t.Fatalf("the fake minted %d tokens, want 1: a replica that cannot open the token mints none", len(minted))
	}
}

func TestAScopedTokenIsTheBrokersCut(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	tk := replica(t, r.config(testdb.Pool(t, template.Clone(t, "tokens_cut"))))
	got, err := tk.Scoped(context.Background(), tokens.Scope{
		Account: "acme", Repositories: []string{"acme/widgets"},
		Permissions: map[string]string{"contents": "write", "actions": "write", "metadata": "read"},
	})
	if err != nil {
		t.Fatalf("Scoped: %v", err)
	}
	requests := r.http.requests()
	if len(requests) != 1 {
		t.Fatalf("%d token requests, want 1", len(requests))
	}
	var asked struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(requests[0]), &asked); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"contents": "read", "metadata": "read"}; !maps.Equal(asked.Permissions, want) {
		t.Fatalf("asked for %v, want %v: each permission at no level above the installation's, none it lacks", asked.Permissions, want)
	}
	if want := []string{"widgets"}; !slices.Equal(asked.Repositories, want) {
		t.Fatalf("asked for repositories %q, want %q: by name, without the owner", asked.Repositories, want)
	}
	minted := r.minted()
	if len(minted) != 1 || minted[0].Value != got.Value || got.Generation != 0 {
		t.Fatalf("Scoped answered %+v, want the one token minted, at generation 0", got)
	}
}

func TestAScopedTokenHoldingMoreThanAskedIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer map[string]any
	}{
		{"a permission not asked for", map[string]any{
			"permissions":          map[string]string{"contents": "read", "metadata": "read", "administration": "write"},
			"repository_selection": "selected", "repositories": []map[string]string{{"name": "widgets"}},
		}},
		{"a level past the one asked for", map[string]any{
			"permissions":          map[string]string{"contents": "write", "metadata": "read"},
			"repository_selection": "selected", "repositories": []map[string]string{{"name": "widgets"}},
		}},
		{"every repository", map[string]any{
			"permissions":          map[string]string{"contents": "read", "metadata": "read"},
			"repository_selection": "all",
		}},
		{"a repository not asked for", map[string]any{
			"permissions":          map[string]string{"contents": "read", "metadata": "read"},
			"repository_selection": "selected", "repositories": []map[string]string{{"name": "widgets"}, {"name": "gadgets"}},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			const wider = "ghs_widerthanaskedwiderthanaskedwider"
			r.fake.Handle("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
				answer := maps.Clone(row.answer)
				answer["token"], answer["expires_at"] = wider, r.clock.Now().Add(time.Hour).Format(time.RFC3339)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(answer)
			})
			var revoked atomic.Value
			r.fake.Handle("DELETE /installation/token", func(w http.ResponseWriter, req *http.Request) {
				revoked.Store(req.Header.Get("Authorization"))
				w.WriteHeader(http.StatusNoContent)
			})
			tk := replica(t, r.config(testdb.Pool(t, template.Clone(t, "tokens_wider"))))
			got, err := tk.Scoped(context.Background(), tokens.Scope{
				Account: "acme", Repositories: []string{"acme/widgets"},
				Permissions: map[string]string{"contents": "read", "metadata": "read"},
			})
			if err == nil || got != (tokens.Token{}) {
				t.Fatalf("Scoped = %+v, %v, want no token and an error", got, err)
			}
			if strings.Contains(err.Error(), wider) {
				t.Fatalf("the error quotes the token: %v", err)
			}
			if auth, _ := revoked.Load().(string); auth != "Bearer "+wider {
				t.Fatalf("the revoke carried %q, want the wider token", auth)
			}
		})
	}
}

func TestAScopedTokenIsReused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	tk := replica(t, r.config(testdb.Pool(t, template.Clone(t, "tokens_reuse"))))
	scope := tokens.Scope{Account: "acme", Repositories: []string{"acme/widgets"}, Permissions: map[string]string{"contents": "read", "metadata": "read"}}
	scoped := func() tokens.Token {
		t.Helper()
		token, err := tk.Scoped(context.Background(), scope)
		if err != nil {
			t.Fatalf("Scoped: %v", err)
		}
		return token
	}
	first := scoped()
	r.clock.set(first.Expires.Add(-5*time.Minute - time.Second))
	if got := scoped(); got != first || len(r.minted()) != 1 {
		t.Fatalf("more than five minutes before its expiry, Scoped answered %+v after %d mints, want %+v after 1", got, len(r.minted()), first)
	}
	r.clock.set(first.Expires.Add(-5 * time.Minute))
	if got := scoped(); got == first || len(r.minted()) != 2 {
		t.Fatalf("five minutes before its expiry, Scoped answered %+v after %d mints, want a new token after 2", got, len(r.minted()))
	}
}

func TestADatabaseOutageGivesEachReplicaItsOwnToken(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	pool := testdb.Pool(t, template.Clone(t, "tokens_outage"))
	pool.Close()
	reg := prometheus.NewRegistry()
	cfg := r.config(pool)
	cfg.Budget = budget.New(reg, slog.New(slog.DiscardHandler), r.clock.Now)
	first, second := replica(t, cfg), replica(t, r.config(pool))
	a, b := current(t, first), current(t, second)
	if a.Value == b.Value || a.Generation >= 0 || b.Generation >= 0 {
		t.Fatalf("the replicas hold %+v and %+v, want a token of each one's own at a negative generation", a, b)
	}
	if again := current(t, first); again != a {
		t.Fatalf("a second Current answered %+v, want %+v", again, a)
	}
	if minted := r.minted(); len(minted) != 2 {
		t.Fatalf("the fake minted %d tokens, want one per replica", len(minted))
	}
	if got := gauge(t, reg, "github_gateway_degraded", map[string]string{"part": "database"}); got != 1 {
		t.Fatalf("github_gateway_degraded{part=database} = %v, want 1", got)
	}
}

func TestATokenOfADegradedReplicaIsItsOwn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first, second := replica(t, r.config(nil)), replica(t, r.config(nil))
	a, b := current(t, first), current(t, second)
	if a.Value == b.Value {
		t.Fatalf("both replicas hold %+v, want a token of each one's own", a)
	}
	if again, other := current(t, first), current(t, second); again != a || other != b {
		t.Fatalf("second reads answered %+v and %+v, want %+v and %+v", again, other, a, b)
	}
	if minted := r.minted(); len(minted) != 2 {
		t.Fatalf("the fake minted %d tokens, want one per replica", len(minted))
	}
}

func TestAReplicaReturnsToTheSharedTokenWhenTheDatabaseIsBack(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	databaseURL := template.Clone(t, "tokens_back")
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	name := pgx.Identifier{strings.TrimPrefix(parsed.Path, "/")}.Sanitize()
	admin := testdb.Pool(t, testdb.Server(t))
	ctx := context.Background()
	allow := func(on bool) {
		t.Helper()
		if _, err := admin.Exec(ctx, "alter database "+name+" allow_connections "+map[bool]string{true: "true", false: "false"}[on]); err != nil {
			t.Fatal(err)
		}
	}
	allow(false)
	t.Cleanup(func() { allow(true) })
	pgConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	pgConfig.BeforeConnect = func(context.Context, *pgx.ConnConfig) error {
		attempts.Add(1)
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, pgConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	reg := prometheus.NewRegistry()
	cfg := r.config(pool)
	cfg.Budget = budget.New(reg, slog.New(slog.DiscardHandler), r.clock.Now)
	returning := replica(t, cfg)
	own := current(t, returning)
	if own.Generation >= 0 {
		t.Fatalf("with the database refusing connections the replica holds %+v, want its own token", own)
	}
	// An unreachable database can take a connect timeout to say so: a degraded replica tries it
	// again only once its 30 s pass, not at every read. Its listener's own tries, one a second,
	// can add one within this burst.
	before := attempts.Load()
	r.clock.set(start.Add(29 * time.Second))
	for range 5 {
		if got := current(t, returning); got != own {
			t.Fatalf("within 30 s the replica holds %+v, want its own %+v still", got, own)
		}
	}
	if tried := attempts.Load() - before; tried > 2 {
		t.Fatalf("five reads within 30 s of the failure tried the database %d times", tried)
	}

	allow(true)
	r.clock.set(start.Add(30 * time.Second))
	shared := current(t, returning)
	if shared.Generation != 1 {
		t.Fatalf("30 s on, with the database back, the replica holds %+v, want the shared token at generation 1", shared)
	}
	if got := current(t, replica(t, r.config(testdb.Pool(t, databaseURL)))); got != shared {
		t.Fatalf("another replica holds %+v, want the shared %+v", got, shared)
	}
	if got := gauge(t, reg, "github_gateway_degraded", map[string]string{"part": "database"}); got != 0 {
		t.Fatalf("github_gateway_degraded{part=database} = %v, want 0", got)
	}
}

func TestAFailedRotationKeepsTheTokenItHas(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	tk := replica(t, r.config(testdb.Pool(t, template.Clone(t, "tokens_failed"))))
	old := current(t, tk)
	r.fake.Handle("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
	})
	r.clock.set(old.Expires.Add(-9 * time.Minute))
	if got := current(t, tk); got != old {
		t.Fatalf("with GitHub failing the mint, Current answered %+v, want the token that still has nine minutes, %+v", got, old)
	}
	r.clock.set(old.Expires.Add(-time.Minute))
	if got, err := tk.Current(context.Background(), installation); err == nil {
		t.Fatalf("with a minute left and GitHub failing the mint, Current answered %+v, want an error", got)
	}
}

func TestAnUnknownAccountReReadsTheListingOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	tk := replica(t, r.config(testdb.Pool(t, template.Clone(t, "tokens_listing"))))
	ctx := context.Background()
	if n := r.listings(); n != 1 {
		t.Fatalf("New read the listing %d times, want 1", n)
	}
	acme, err := tk.Installation(ctx, "Acme")
	if err != nil || acme.ID != installation || acme.Account != "acme" || acme.Permissions["contents"] != "read" {
		t.Fatalf("Installation(Acme) = %+v, %v, want installation %d of acme", acme, err, installation)
	}
	if !tk.Installations().Has("ACME") || tk.Installations().Permissions("acme")["pull_requests"] != "read" {
		t.Fatal("Installations does not name acme with its permissions")
	}
	if n := r.listings(); n != 1 {
		t.Fatalf("a known account read the listing again: %d reads", n)
	}
	if _, err := tk.Installation(ctx, "beta"); !errors.Is(err, tokens.ErrUnknownInstallation) {
		t.Fatalf("Installation(beta) = %v, want ErrUnknownInstallation", err)
	}
	if n := r.listings(); n != 2 {
		t.Fatalf("an unknown account read the listing %d times in all, want 2", n)
	}
	r.fake.SetInstallation(172, "beta", map[string]string{"issues": "write"})
	if beta, err := tk.Installation(ctx, "beta"); err != nil || beta.ID != 172 {
		t.Fatalf("after beta installed the App, Installation(beta) = %+v, %v, want installation 172", beta, err)
	}
	if !tk.Installations().Has("beta") {
		t.Fatal("Installations does not name beta after the listing that found it")
	}
}

func TestTheListingIsReadToItsLastPage(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.fake.Handle("GET /app/installations", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Query().Get("page") == "2" {
			_, _ = io.WriteString(w, `[{"id":172,"account":{"login":"Beta"},"permissions":{"issues":"write"}}]`)
			return
		}
		next := *req.URL
		query := next.Query()
		query.Set("page", "2")
		next.RawQuery = query.Encode()
		w.Header().Set("Link", `<`+r.fake.URL()+next.RequestURI()+`>; rel="next", <`+r.fake.URL()+next.RequestURI()+`>; rel="last"`)
		_, _ = io.WriteString(w, `[{"id":171,"account":{"login":"acme"},"permissions":{"contents":"read"}}]`)
	})
	tk := replica(t, r.config(testdb.Pool(t, template.Clone(t, "tokens_pages"))))
	for _, account := range []string{"acme", "beta"} {
		if !tk.Installations().Has(account) {
			t.Errorf("the listing read does not name %s", account)
		}
	}
}

func TestTheAppJWTIsNineMinutesFromAMinuteAgo(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	tk := replica(t, r.config(nil))
	jwt, err := tk.AppJWT()
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("the JWT has %d parts, want 3", len(parts))
	}
	var header struct{ Alg, Typ string }
	var claims struct {
		Iss      string
		Iat, Exp int64
	}
	for i, target := range []any{&header, &claims} {
		raw, err := decodeSegment(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, target); err != nil {
			t.Fatal(err)
		}
	}
	now := r.clock.Now().Unix()
	if header.Alg != "RS256" || claims.Iss != appID || claims.Iat != now-60 || claims.Exp != now+9*60 {
		t.Fatalf("header %+v, claims %+v; want RS256, iss %s, iat %d, exp %d", header, claims, appID, now-60, now+9*60)
	}
}

func decodeSegment(segment string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(segment)
}
