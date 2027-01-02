package delivery

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	authoritytest "github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	githubapitest "github.com/sjawhar/envoy/internal/githubtest"
)

// defaultBranchEditBody is GitHub's repository event that changes acme/widgets' (GitHub id 3130)
// default branch from master.
func defaultBranchEditBody() map[string]any {
	return map[string]any{
		"action":  "edited",
		"changes": map[string]any{"default_branch": map[string]any{"from": "master"}},
		"repository": map[string]any{"id": float64(3130), "full_name": "acme/widgets", "name": "widgets",
			"owner": map[string]any{"login": "acme"}, "default_branch": "trunk"},
		"installation": map[string]any{"id": float64(2)},
	}
}

// defaultBranchEnvelope is the envelope the listener publishes for defaultBranchEditBody under delivery.
func defaultBranchEnvelope(t *testing.T, delivery string) *contracts.Envelope {
	t.Helper()
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "repository", Delivery: delivery,
		EventID: "event-" + delivery, TraceID: "trace-" + delivery, Body: defaultBranchEditBody()}, "@legion")
	if len(items) != 1 || items[0].Topic != contracts.GithubSubject("acme", "widgets", contracts.GitHubRepositoryDefaultBranchKind) {
		t.Fatalf("setup: the normalizer published %+v for a change of the default branch; want one envelope on its own subject", items)
	}
	return &items[0]
}

// defaultBranchApplication is what applying an envelope can move: acme/widgets' generation, the
// deliveries each effect holds, and the github_repository.invalidated events.
type defaultBranchApplication struct {
	generation                                          int64
	authorityEffects, defaultBranchEffects, invalidated int
}

func readDefaultBranchApplication(t *testing.T, ctx context.Context, pool *store.Pool) defaultBranchApplication {
	t.Helper()
	var state defaultBranchApplication
	if err := pool.QueryRow(ctx, `select
		(select count(*) from applied_deliveries where effect = 'github_authority'),
		(select count(*) from applied_deliveries where effect = 'repository_default_branch'),
		(select count(*) from events where type = $1)`, wireevents.GitHubRepositoryInvalidatedEvent).
		Scan(&state.authorityEffects, &state.defaultBranchEffects, &state.invalidated); err != nil {
		t.Fatalf("read what the deliveries applied: %v", err)
	}
	state.generation = authoritytest.Generation(t, pool, "acme/widgets")
	return state
}

// A change of a repository's default branch, on its own envelope kind, clears the stored facts of
// that repository by id and name and records those clears; it moves no generation, appends no
// github_repository.invalidated, claims no github_authority effect and asks GitHub nothing. A rename
// of the same repository, routed next, ends authority, so the test sees an end where one happens.
func TestADefaultBranchEnvelopeClearsTheStoredFactsAndEndsNoAuthority(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	authoritytest.SeedGeneration(t, pool, "acme/widgets", 3130)
	seedNamedRow(t, ctx, pool, "acme/widgets", 3130)
	seedNamedRow(t, ctx, pool, "acme/other", 8)
	var requests atomic.Int32
	client := newAppClient(t, githubapitest.Spec{Record: func(*http.Request) { requests.Add(1) }, Handle: http.NotFound})
	in := &Intake{pool: pool, github: client, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	before := readDefaultBranchApplication(t, ctx, pool)
	if handled, failures := in.route(ctx, nil, defaultBranchEnvelope(t, "default-branch")); handled || failures != nil {
		t.Fatalf("route the change of the default branch: handled=%t failures=%v", handled, failures)
	}
	if after, want := readDefaultBranchApplication(t, ctx, pool), (defaultBranchApplication{generation: before.generation, defaultBranchEffects: 1}); after != want {
		t.Fatalf("after the change of the default branch: %+v; want %+v: the generation kept, no github_authority effect, no invalidation, one repository_default_branch effect",
			after, want)
	}
	if sent := requests.Load(); sent != 0 {
		t.Fatalf("the change of the default branch sent %d GitHub requests, want none", sent)
	}
	requireCleared(t, ctx, pool, "after the change of the default branch", "acme/widgets", true)
	requireCleared(t, ctx, pool, "after the change of acme/widgets' default branch", "acme/other", false)
	if clears, want := readFactClears(t, ctx, pool), []string{"id 3130", "name acme/widgets"}; !slices.Equal(clears, want) {
		t.Fatalf("after the change of the default branch repository_fact_clears holds %q; want %q", clears, want)
	}

	if handled, failures := in.route(ctx, nil, authorityTestEnvelope(t, "rename", "renamed")); handled || failures != nil {
		t.Fatalf("setup: route the rename: handled=%t failures=%v", handled, failures)
	}
	if renamed := readDefaultBranchApplication(t, ctx, pool); renamed.generation != before.generation+1 || renamed.authorityEffects != 1 || renamed.invalidated != 1 {
		t.Fatalf("setup: after a rename of the same repository: %+v; want the generation %d, one github_authority effect and one invalidation",
			renamed, before.generation+1)
	}
	if _, err := client.Installation(ctx, "acme", "widgets"); err == nil || requests.Load() == 0 {
		t.Fatalf("setup: the control request through the intake's client: error %v, %d requests counted; want its refusal, counted", err, requests.Load())
	}
}

// A redelivery of a default-branch envelope that was applied finds its effect claimed and records no
// later clear: the clears keep their time, and names a read stored after the first delivery stand.
// Another delivery of a change of the default branch records a later clear and clears them.
func TestARedeliveredDefaultBranchEnvelopeRecordsNoLaterClear(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	authoritytest.SeedGeneration(t, pool, repo, 3130)
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	route := func(what string, envelope *contracts.Envelope) {
		t.Helper()
		if handled, failures := in.route(ctx, nil, envelope); handled || failures != nil {
			t.Fatalf("route %s: handled=%t failures=%v", what, handled, failures)
		}
	}
	route("the first delivery", defaultBranchEnvelope(t, "default-branch"))
	first, found := factClearTime(t, ctx, pool, "name", repo)
	if !found {
		t.Fatalf("the first delivery recorded no clear of %s", repo)
	}
	afterDatabaseTime(t, ctx, pool, first)
	answer := githubapp.RepositoryAnswer{ID: 3130, DefaultBranch: "trunk", FullName: repo}
	storeRead(t, ctx, pool, events.NewBroker(), repo, answer, time.Now())
	requireNamed(t, "setup: a read after the first delivery", requireFactsRow(t, ctx, pool, "setup: a read after the first delivery", repo), answer)

	route("the redelivery", defaultBranchEnvelope(t, "default-branch"))
	for _, scope := range [][2]string{{"id", "3130"}, {"name", repo}} {
		if at, found := factClearTime(t, ctx, pool, scope[0], scope[1]); !found || !at.Equal(first) {
			t.Errorf("after the redelivery the clear of %s %s is at %s (found=%t); want the first delivery's %s",
				scope[0], scope[1], at.Format(time.RFC3339Nano), found, first.Format(time.RFC3339Nano))
		}
	}
	requireNamed(t, "after the redelivery", requireFactsRow(t, ctx, pool, "after the redelivery", repo), answer)
	if state := readDefaultBranchApplication(t, ctx, pool); state.defaultBranchEffects != 1 {
		t.Fatalf("after the redelivery the repository_default_branch effect holds %d deliveries, want the 1 delivery", state.defaultBranchEffects)
	}

	route("another delivery", defaultBranchEnvelope(t, "default-branch-again"))
	if later, found := factClearTime(t, ctx, pool, "name", repo); !found || !later.After(first) {
		t.Fatalf("setup: after another delivery the clear of %s is at %s (found=%t); want one later than %s",
			repo, later.Format(time.RFC3339Nano), found, first.Format(time.RFC3339Nano))
	}
	if row := requireFactsRow(t, ctx, pool, "after another delivery", repo); row.paired || row.fullName != nil {
		t.Fatalf("setup: after another delivery the row holds %s; want its names cleared", row)
	}
}
