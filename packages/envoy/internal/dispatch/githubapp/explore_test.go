//go:build testhooks

package githubapp_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest/explore"
)

var (
	exploreSeed      = flag.Uint64("explore.seed", 20270102, "the seed of TestExploreRepositoryReads' schedules")
	exploreSchedules = flag.Int("explore.schedules", 3000, "how many schedules TestExploreRepositoryReads runs")
	exploreIndex     = flag.Int("explore.index", -1, "run only the schedule of this index")
	exploreMode      = flag.String("explore.mode", "head", "head: check the code against the model of main; conformance: require main's code to equal the model")
	exploreStall     = flag.Duration("explore.stall", 10*time.Second, "how long, in real time, a step waits for the actor it moved")
)

const exploreShards = 16

// exploreSystem is the code under test: clients of one shared ConditionalReads built for the
// schedule's role and bound.
type exploreSystem struct {
	clients []*githubapp.Client
}

func buildExploreSystem(t testing.TB, cfg explore.Config) func(http.RoundTripper) explore.System {
	// Conformance holds the cache to the model of main, so it runs with the map off: on main's code
	// (whose hook ignores it), and on this code, where the map-off cache must be main's.
	keep := cfg.Role.KeepsRepositories() && *exploreMode != "conformance"
	return func(transport http.RoundTripper) explore.System {
		reads := githubapp.NewConditionalReadsBoundedForTest(cfg.Limit, keep)
		system := &exploreSystem{}
		for _, cc := range cfg.Clients {
			client, err := githubapp.NewRepositoryReader(explore.Base,
				func(context.Context, string, string) (string, int64, time.Time, error) {
					return "", 0, time.Time{}, errors.New("explore: no token source")
				},
				githubapp.WithHTTPClient(&http.Client{Transport: transport}),
				githubapp.WithConditionalReads(reads),
				githubapp.WithRequestTimeout(time.Hour))
			if err != nil {
				t.Fatalf("build an explorer client: %v", err)
			}
			expires := time.Now().Add(24 * time.Hour)
			for _, token := range slices.Sorted(mapKeys(cc.Tokens)) {
				client.RegisterInstallationToken(token, cc.Tokens[token], expires)
			}
			for _, alias := range slices.Sorted(mapKeys(cc.Aliases)) {
				client.ScopeTokenAs(alias, cc.Aliases[alias])
			}
			system.clients = append(system.clients, client)
		}
		return system
	}
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for key := range m {
			if !yield(key) {
				return
			}
		}
	}
}

func (s *exploreSystem) Do(ctx context.Context, op explore.Op) string {
	client := s.clients[op.Client]
	switch op.Kind {
	case explore.OpRepository:
		answer, err := client.Repository(ctx, op.Token, op.Owner, op.Name)
		return repositoryVerdict(answer, err)
	case explore.OpRead:
		body, status, header, err := client.Read(ctx, op.Token, op.Path)
		return readVerdict(body, status, header, err)
	case explore.OpReadAccept:
		body, status, header, err := githubapp.ReadWithAcceptForTest(ctx, client, op.Token, op.Path, explore.AcceptRaw)
		return readVerdict(body, status, header, err)
	case explore.OpOwnValidator:
		body, status, header, err := client.ReadConditionalWithin(ctx, op.Token, op.Path, op.ETag, explore.ResponseLimit)
		return readVerdict(body, status, header, err)
	case explore.OpUnconditional:
		body, status, header, err := client.Read(githubapp.Unconditional(ctx), op.Token, op.Path)
		return readVerdict(body, status, header, err)
	case explore.OpUser:
		answer, err := client.RepositoryAuthorityREST(ctx, githubapp.UserCredential(op.Token, explore.UserID), op.Owner, op.Name)
		return userVerdict(answer, err)
	}
	return "unknown op"
}

func errorClass(err error) string {
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.As(err, &tooLarge):
		return "too-large"
	case errors.Is(err, githubapp.ErrRepositoryUnreadable):
		return "unreadable"
	}
	return "error"
}

func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return fmt.Sprintf("%d:%s", len(body), hex.EncodeToString(sum[:6]))
}

func readVerdict(body []byte, status int, header http.Header, err error) string {
	if err != nil {
		return "err=" + errorClass(err)
	}
	return fmt.Sprintf("status=%d etag=%q hdr=%q body=%s", status, header.Get("ETag"), header.Get("X-Explore-Hdr"), digest(body))
}

func repositoryVerdict(answer githubapp.RepositoryAnswer, err error) string {
	if err != nil {
		return "err=" + errorClass(err)
	}
	return fmt.Sprintf("id=%d branch=%q full=%q fork=%t", answer.ID, answer.DefaultBranch, answer.FullName, answer.Fork)
}

func userVerdict(answer githubapp.Repository, err error) string {
	if err != nil {
		return "err=" + errorClass(err)
	}
	return fmt.Sprintf("id=%d visibility=%q", answer.ID, answer.Visibility)
}

// interpretExplore is the verdict main's code gives an op whose read saw view: Client.Repository
// (commits.go:464-481) and RepositoryAuthorityREST (repository_authority.go:57-79) at main, over
// the REST layer's answer the model computes.
func interpretExplore(op explore.Op, view explore.View) string {
	if view.Err != "" {
		return "err=" + view.Err
	}
	switch op.Kind {
	case explore.OpRepository:
		repoFull := op.Owner + "/" + op.Name
		if err := githubapp.CheckRepositoryResponse(view.Status, view.Header, view.Body, repoFull, explore.Base+githubapp.RepoPath(op.Owner, op.Name)); err != nil {
			return repositoryVerdict(githubapp.RepositoryAnswer{}, err)
		}
		var answer githubapp.RepositoryAnswer
		if err := json.Unmarshal(view.Body, &answer); err != nil || answer.DefaultBranch == "" {
			return "err=error"
		}
		return repositoryVerdict(answer, nil)
	case explore.OpUser:
		switch view.Status {
		case http.StatusNotFound, http.StatusForbidden, http.StatusUnauthorized:
			return userVerdict(githubapp.Repository{}, githubapp.ErrRepositoryUnreadable)
		case http.StatusOK:
		default:
			return "err=error"
		}
		var answer struct {
			ID         int64  `json:"id"`
			Visibility string `json:"visibility"`
		}
		if err := json.Unmarshal(view.Body, &answer); err != nil {
			return "err=error"
		}
		return userVerdict(githubapp.Repository{ID: answer.ID, Visibility: strings.ToUpper(answer.Visibility)}, nil)
	}
	return readVerdict(view.Body, view.Status, view.Header, nil)
}

// exploreOne runs s on the code and on the model, and checks the code against the model.
func exploreOne(t testing.TB, s explore.Schedule) ([]explore.Failure, explore.Tally, explore.Run, explore.Run) {
	head := explore.RunSystem(s, buildExploreSystem(t, s.Config), *exploreStall)
	main := explore.RunModel(s, false)
	if *exploreMode == "conformance" {
		return explore.Conform(s, head, main, interpretExplore), explore.Tally{Schedules: 1, Requests: len(head.Requests)}, head, main
	}
	design := explore.RunModel(s, true)
	failures, tally := explore.Check(s, head, main, design, interpretExplore)
	return failures, tally, head, main
}

func sameCheck(failures []explore.Failure, check string) bool {
	return slices.ContainsFunc(failures, func(f explore.Failure) bool { return f.Check == check })
}

// reportExplore shrinks a failing schedule (except where an actor stalled, each run of which waits
// out the stall bound) and reports it: the replay flags, the schedule as a Go literal, the two
// columns of requests and the failed checks.
func reportExplore(t *testing.T, s explore.Schedule, failures []explore.Failure) {
	t.Helper()
	check := failures[0].Check
	if !sameCheck(failures, "C-4") && !sameCheck(failures, "conformance") || *exploreMode == "conformance" && !sameCheck(failures, "C-4") {
		s = explore.Shrink(s, func(candidate explore.Schedule) bool {
			again, _, _, _ := exploreOne(t, candidate)
			return sameCheck(again, check)
		}, 300)
	}
	shrunk, _, head, main := exploreOne(t, s)
	if len(shrunk) == 0 {
		shrunk = failures
	}
	lines := make([]string, 0, len(shrunk))
	for _, f := range shrunk {
		lines = append(lines, f.String())
	}
	t.Errorf("explore: seed=%d index=%d role=%s limit=%d clients=%d mode=%s (replay: -explore.seed=%d -explore.index=%d -explore.mode=%s)\nschedule:\n%#v\nrequests:\n%sfailed:\n%s",
		s.Seed, s.Index, s.Config.Role, s.Config.Limit, len(s.Config.Clients), *exploreMode, s.Seed, s.Index, *exploreMode,
		s, explore.Table(head, main), strings.Join(lines, "\n"))
}

// TestExploreRepositoryReads runs seeded random schedules of reads of a shared conditional cache,
// with GitHub's answers held and released in random orders, on the code and on an independent model
// of main, and holds the code to main request by request and hour by hour (explore.Check).
func TestExploreRepositoryReads(t *testing.T) {
	t.Parallel()
	started := time.Now()
	t.Logf("explore: seed=%d schedules=%d mode=%s", *exploreSeed, *exploreSchedules, *exploreMode)
	var mu sync.Mutex
	var total explore.Tally
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		t.Logf("MEASURE explore E1 mode=%s seed=%d schedules=%d requests=%d matched=%v max_per_occurrence=%d credential_hours=%d hours_head_above_main=%d most_above=%d stalls=%d wall=%s",
			*exploreMode, *exploreSeed, total.Schedules, total.Requests, total.Matched, total.MaxPerOccurrence, total.CredentialHours,
			total.HeadAboveMain, total.MostAbove, total.Stalls, time.Since(started).Round(time.Millisecond))
		want := *exploreSchedules
		if *exploreIndex >= 0 {
			want = 1
		}
		if total.Schedules == 0 || !t.Failed() && total.Schedules != want {
			t.Errorf("explore ran %d schedules, want %d (seed=%d index=%d): an empty or short run checks nothing", total.Schedules, want, *exploreSeed, *exploreIndex)
		}
	})
	if *exploreIndex >= 0 {
		// A replay runs the one schedule it names, whatever -explore.schedules says.
		s := explore.Generate(*exploreSeed, uint64(*exploreIndex))
		failures, tally, _, _ := exploreOne(t, s)
		mu.Lock()
		total.Add(tally)
		mu.Unlock()
		if len(failures) > 0 {
			reportExplore(t, s, failures)
		}
		return
	}
	for shard := range exploreShards {
		t.Run(fmt.Sprintf("shard-%02d", shard), func(t *testing.T) {
			t.Parallel()
			for i := shard; i < *exploreSchedules; i += exploreShards {
				s := explore.Generate(*exploreSeed, uint64(i))
				failures, tally, _, _ := exploreOne(t, s)
				mu.Lock()
				total.Add(tally)
				mu.Unlock()
				if len(failures) > 0 {
					reportExplore(t, s, failures)
					return
				}
			}
		})
	}
}

// fixedConfig is one client of installations 7 and 9 over acme/widgets and the fillers, with a
// bound of units answers.
func fixedConfig(role explore.Role, units, clients int) explore.Config {
	cfg := explore.Config{Role: role, Repos: []explore.RepoConfig{{ID: 7, Owner: "acme", Name: "widgets", DefaultBranch: "main"}},
		Fillers: []explore.FillerConfig{
			{Owner: "acme", Name: "f0"}, {Owner: "acme", Name: "f1"}, {Owner: "acme", Name: "f2"}, {Owner: "acme", Name: "f3"},
			{Owner: "beta", Name: "g0"}, {Owner: "beta", Name: "g1"},
		}}
	for client := range clients {
		cfg.Clients = append(cfg.Clients, explore.StandardClient(client))
	}
	cfg.Limit = explore.UnitLimit(cfg, units)
	return cfg
}

func repositoryOp(client int) explore.Op {
	return explore.Op{Kind: explore.OpRepository, Client: client, Token: explore.Token(7, client, "a"), Owner: "acme", Name: "widgets"}
}

func fillerOp(owner, name string) explore.Op {
	installation := int64(7)
	if owner == "beta" {
		installation = 9
	}
	return explore.Op{Kind: explore.OpRead, Token: explore.Token(installation, 0, "a"), Path: explore.FillerConfig{Owner: owner, Name: name}.Path()}
}

// s2Schedule is the review's schedule S2: X and then the repository R fill the cache; X is read
// and held; Y evicts; X lands; two reads of X at once. With k > 1, k-1 more fillers stand between X
// and R and each is read again while X is held, so X is oldest again in the design's cache.
func s2Schedule(role explore.Role, k int, x, y, between []explore.Op) explore.Schedule {
	b := explore.NewBuilder(fixedConfig(role, k, 1))
	b.Release(b.Start(x[0]))
	for _, op := range between {
		b.Release(b.Start(op))
	}
	b.Release(b.Start(repositoryOp(0)))
	held := b.Start(x[0])
	for _, op := range between {
		b.Release(b.Start(op))
	}
	b.Release(b.Start(y[0]))
	b.Release(held)
	first, second := b.Start(x[0]), b.Start(x[0])
	b.Release(first)
	b.Release(second)
	return b.Schedule()
}

type fixedCase struct {
	name     string
	schedule explore.Schedule
	// head and main are each actor's statuses on the wire, by actor; counts are charged/total by
	// credential; s2 is the number of excess charged requests matched to K-S2.
	head, main             map[int]string
	headCounts, mainCounts map[string]string
	s2                     int
	// wire, where set, checks that head's run exercised what the case is about.
	wire func(t *testing.T, head explore.Run)
}

func fixedCases() []fixedCase {
	x, y := fillerOp("acme", "f0"), fillerOp("acme", "f1")
	gx, gy := fillerOp("beta", "g0"), fillerOp("beta", "g1")
	var cases []fixedCase

	// S2, one slot: the repository answer takes its place in the least-recently-used cache as in
	// main's and evicts X there too, so the code is main's (4/6) and no excess needs K-S2.
	cases = append(cases, fixedCase{
		name:       "S2",
		schedule:   s2Schedule(explore.RoleAPI, 1, []explore.Op{x}, []explore.Op{y}, nil),
		head:       map[int]string{0: "200", 1: "200", 2: "200", 3: "200", 4: "304", 5: "304"},
		main:       map[int]string{0: "200", 1: "200", 2: "200", 3: "200", 4: "304", 5: "304"},
		headCounts: map[string]string{"installation:7": "4/6"},
		mainCounts: map[string]string{"installation:7": "4/6"},
	})
	// S2 at K=3: two fillers between X and R, each read again while X is held.
	between := []explore.Op{fillerOp("acme", "f2"), fillerOp("acme", "f3")}
	cases = append(cases, fixedCase{
		name:     "S2-K3",
		schedule: s2Schedule(explore.RoleAPI, 3, []explore.Op{x}, []explore.Op{y}, between),
		// Actors: 0 X, 1 f2, 2 f3, 3 R, 4 X held, 5 f2, 6 f3, 7 Y, 8 X, 9 X.
		head:       map[int]string{0: "200", 1: "200", 2: "200", 3: "200", 4: "200", 5: "304", 6: "304", 7: "200", 8: "304", 9: "304"},
		main:       map[int]string{0: "200", 1: "200", 2: "200", 3: "200", 4: "200", 5: "304", 6: "304", 7: "200", 8: "304", 9: "304"},
		headCounts: map[string]string{"installation:7": "6/10"},
		mainCounts: map[string]string{"installation:7": "6/10"},
	})
	// S2 in a worker instance: exactly main's.
	cases = append(cases, fixedCase{
		name:       "worker-S2",
		schedule:   s2Schedule(explore.RoleWorker, 1, []explore.Op{x}, []explore.Op{y}, nil),
		head:       map[int]string{0: "200", 1: "200", 2: "200", 3: "200", 4: "304", 5: "304"},
		main:       map[int]string{0: "200", 1: "200", 2: "200", 3: "200", 4: "304", 5: "304"},
		headCounts: map[string]string{"installation:7": "4/6"},
		mainCounts: map[string]string{"installation:7": "4/6"},
	})
	// S2 in a mixed-role process with X and Y on installation 9, beside the results client's R on
	// installation 7: R evicts X as in main's, so installation 9 pays main's charges.
	cases = append(cases, fixedCase{
		name:       "S2-mixed-role",
		schedule:   s2Schedule(explore.RoleAll, 1, []explore.Op{gx}, []explore.Op{gy}, nil),
		head:       map[int]string{0: "200", 1: "200", 2: "200", 3: "200", 4: "304", 5: "304"},
		main:       map[int]string{0: "200", 1: "200", 2: "200", 3: "200", 4: "304", 5: "304"},
		headCounts: map[string]string{"installation:7": "1/1", "installation:9": "3/5"},
		mainCounts: map[string]string{"installation:7": "1/1", "installation:9": "3/5"},
	})
	// The map's answer returns to the cache, one slot: X evicts R; the map answers R's reread with
	// a validator (304 here, 200 in main's), and the cache takes R back as main's takes its 200, so
	// X's reread is main's 200.
	back := explore.NewBuilder(fixedConfig(explore.RoleAPI, 1, 1))
	for _, op := range []explore.Op{repositoryOp(0), x, repositoryOp(0), x} {
		back.Release(back.Start(op))
	}
	// Review round 2, H1: R is held with a validator from the cache, X evicts R, and the 304 lands
	// with a changed header. Main's identity check finds no entry in its cache and keeps X; the map
	// takes the change, the cache does not, so X's reread is main's 304.
	evicted := explore.NewBuilder(fixedConfig(explore.RoleAPI, 1, 1))
	evicted.Release(evicted.Start(repositoryOp(0)))
	pending := evicted.Start(repositoryOp(0))
	evicted.Release(evicted.Start(x))
	evicted.Apply(explore.Event{Kind: explore.Header})
	evicted.Release(pending)
	evicted.Release(evicted.Start(x))
	cases = append(cases, fixedCase{
		name:       "changed-304-after-eviction",
		schedule:   evicted.Schedule(),
		head:       map[int]string{0: "200", 1: "304", 2: "200", 3: "304"},
		main:       map[int]string{0: "200", 1: "304", 2: "200", 3: "304"},
		headCounts: map[string]string{"installation:7": "2/4"},
		mainCounts: map[string]string{"installation:7": "2/4"},
	})
	cases = append(cases, fixedCase{
		name:       "map-answer-returns",
		schedule:   back.Schedule(),
		head:       map[int]string{0: "200", 1: "200", 2: "304", 3: "200"},
		main:       map[int]string{0: "200", 1: "200", 2: "200", 3: "200"},
		headCounts: map[string]string{"installation:7": "3/4"},
		mainCounts: map[string]string{"installation:7": "4/4"},
	})

	// S2m on a repository key (the review's schedule): R's first read is held and will land
	// untagged; a second read primes R; X evicts R from the one-answer cache; a read of R is held
	// (the map's validator, 304 here; 200 in main's); the untagged answer lands and drops R in
	// both; the held answer lands: the map stays without R, and the cache stores the answer as
	// main's stores its 200, so the two reads of R after it are main's 304s (4/6 on both). At two
	// answers X evicts nothing, and both pay 5/6.
	cases = append(cases, fixedCase{
		name:     "S2m",
		schedule: s2mSchedule(1, x),
		// Actors: 0 untagged R, 1 R, 2 X, 3 R held, 4 R, 5 R. The held 304 restores nothing in the
		// map, but the cache stores its answer as main's stores its 200, so 4 and 5 are main's.
		head:       map[int]string{0: "200", 1: "200", 2: "200", 3: "304", 4: "304", 5: "304"},
		main:       map[int]string{0: "200", 1: "200", 2: "200", 3: "200", 4: "304", 5: "304"},
		headCounts: map[string]string{"installation:7": "4/6"},
		mainCounts: map[string]string{"installation:7": "4/6"},
	})
	cases = append(cases, fixedCase{
		name:       "S2m-two-slots",
		schedule:   s2mSchedule(2, x),
		head:       map[int]string{0: "200", 1: "200", 2: "200", 3: "304", 4: "200", 5: "200"},
		main:       map[int]string{0: "200", 1: "200", 2: "200", 3: "304", 4: "200", 5: "200"},
		headCounts: map[string]string{"installation:7": "5/6"},
		mainCounts: map[string]string{"installation:7": "5/6"},
	})

	// The key split: two clients of one cache read one repository; one store holds the key, so
	// the second read revalidates as in main (1/2 both).
	split := explore.NewBuilder(fixedConfig(explore.RoleAPI, 2, 2))
	split.Release(split.Start(repositoryOp(0)))
	split.Release(split.Start(repositoryOp(1)))
	cases = append(cases, fixedCase{
		name:       "key-split",
		schedule:   split.Schedule(),
		head:       map[int]string{0: "200", 1: "304"},
		main:       map[int]string{0: "200", 1: "304"},
		headCounts: map[string]string{"installation:7": "1/2"},
		mainCounts: map[string]string{"installation:7": "1/2"},
	})

	// A user's read of R stays in the least-recently-used cache: X evicts it in both worlds, so
	// the user's reread sends no validator.
	user := explore.Op{Kind: explore.OpUser, Token: explore.UserToken, Owner: "acme", Name: "widgets"}
	evicted := explore.NewBuilder(fixedConfig(explore.RoleAPI, 1, 1))
	evicted.Release(evicted.Start(user))
	evicted.Release(evicted.Start(x))
	evicted.Release(evicted.Start(user))
	cases = append(cases, fixedCase{
		name:       "scope-split/user-evicted",
		schedule:   evicted.Schedule(),
		head:       map[int]string{0: "200", 1: "200", 2: "200"},
		main:       map[int]string{0: "200", 1: "200", 2: "200"},
		headCounts: map[string]string{"installation:7": "1/1", "user:42": "2/2"},
		mainCounts: map[string]string{"installation:7": "1/1", "user:42": "2/2"},
	})
	// Installation 7's entry for R does not answer installation 9's read of the same URL; each
	// installation's first read is sent in full, as in main.
	second := explore.NewBuilder(fixedConfig(explore.RoleAPI, 2, 1))
	second.Release(second.Start(repositoryOp(0)))
	second.Release(second.Start(explore.Op{Kind: explore.OpRepository, Token: explore.Token(9, 0, "a"), Owner: "acme", Name: "widgets"}))
	cases = append(cases, fixedCase{
		name:       "scope-split/second-installation",
		schedule:   second.Schedule(),
		head:       map[int]string{0: "200", 1: "200"},
		main:       map[int]string{0: "200", 1: "200"},
		headCounts: map[string]string{"installation:7": "1/1", "installation:9": "1/1"},
		mainCounts: map[string]string{"installation:7": "1/1", "installation:9": "1/1"},
	})

	// M7, a late 304 with a changed ETag form after a newer 200: P and B read R with no validator;
	// P's 200 lands; A sends P's ETag; a header changes and B's 200 lands; the ETag turns weak and
	// A's 304 lands against the entry B replaced, which it leaves as it is; C's 304 then writes the
	// weak ETag, and D sends it.
	late := explore.NewBuilder(fixedConfig(explore.RoleAPI, 2, 1))
	p, b := late.Start(repositoryOp(0)), late.Start(repositoryOp(0))
	late.Release(p)
	a := late.Start(repositoryOp(0))
	late.Apply(explore.Event{Kind: explore.Header})
	late.Release(b)
	late.Apply(explore.Event{Kind: explore.FlipWeak})
	late.Release(a)
	late.Release(late.Start(repositoryOp(0)))
	late.Release(late.Start(repositoryOp(0)))
	cases = append(cases, fixedCase{
		name:       "M7-late-304",
		schedule:   late.Schedule(),
		head:       map[int]string{0: "200", 1: "200", 2: "304", 3: "304", 4: "304"},
		main:       map[int]string{0: "200", 1: "200", 2: "304", 3: "304", 4: "304"},
		headCounts: map[string]string{"installation:7": "2/5"},
		mainCounts: map[string]string{"installation:7": "2/5"},
	})

	// A JSON read and a raw read of one repository URL are two entries, in the map as in main's
	// cache.
	asJSON := explore.Op{Kind: explore.OpRead, Token: explore.Token(7, 0, "a"), Path: "/repos/acme/widgets"}
	asRaw := explore.Op{Kind: explore.OpReadAccept, Token: explore.Token(7, 0, "a"), Path: "/repos/acme/widgets"}
	accept := explore.NewBuilder(fixedConfig(explore.RoleAPI, 2, 1))
	for _, op := range []explore.Op{asJSON, asRaw, asJSON, asRaw} {
		accept.Release(accept.Start(op))
	}
	cases = append(cases, fixedCase{
		name:       "accept-split",
		schedule:   accept.Schedule(),
		head:       map[int]string{0: "200", 1: "200", 2: "304", 3: "304"},
		main:       map[int]string{0: "200", 1: "200", 2: "304", 3: "304"},
		headCounts: map[string]string{"installation:7": "2/4"},
		mainCounts: map[string]string{"installation:7": "2/4"},
		wire: func(t *testing.T, head explore.Run) {
			var accepts []string
			for _, r := range head.Requests {
				if r.Actor <= 1 {
					accepts = append(accepts, r.Accept)
				}
			}
			if len(accepts) != 2 || accepts[0] == accepts[1] {
				t.Fatalf("accept-split: UNKNOWN, the fixture is wrong: the JSON read and the raw read sent Accept %q on the wire, not two values, so the case cannot tell the keys apart", accepts)
			}
		},
	})

	// A read of R's former name is answered 301 to /repositories/{id}, whose answer the map keeps:
	// the second read's second hop revalidates.
	renamed := explore.NewBuilder(fixedConfig(explore.RoleAPI, 2, 1))
	renamed.Apply(explore.Event{Kind: explore.Rename, Repo: 0, Name: "acme/widgets2"})
	for range 2 {
		read := renamed.Start(repositoryOp(0))
		renamed.Release(read)
		renamed.Release(read)
	}
	cases = append(cases, fixedCase{
		name:       "rename-301",
		schedule:   renamed.Schedule(),
		head:       map[int]string{0: "301,200", 1: "301,304"},
		main:       map[int]string{0: "301,200", 1: "301,304"},
		headCounts: map[string]string{"installation:7": "3/4"},
		mainCounts: map[string]string{"installation:7": "3/4"},
	})

	// ctl/map-join: two reads of one repository at once each send their own request.
	join := explore.NewBuilder(fixedConfig(explore.RoleAPI, 2, 1))
	join.Release(join.Start(repositoryOp(0)))
	first, later := join.Start(repositoryOp(0)), join.Start(repositoryOp(0))
	join.Release(first)
	join.Release(later)
	cases = append(cases, fixedCase{
		name:       "ctl/map-join",
		schedule:   join.Schedule(),
		head:       map[int]string{0: "200", 1: "304", 2: "304"},
		main:       map[int]string{0: "200", 1: "304", 2: "304"},
		headCounts: map[string]string{"installation:7": "1/3"},
		mainCounts: map[string]string{"installation:7": "1/3"},
	})
	return cases
}

// s2mSchedule is the review's schedule S2m on a cache of units answers.
func s2mSchedule(units int, x explore.Op) explore.Schedule {
	b := explore.NewBuilder(fixedConfig(explore.RoleAPI, units, 1))
	untagged := b.Start(repositoryOp(0))
	b.Release(b.Start(repositoryOp(0)))
	b.Release(b.Start(x))
	held := b.Start(repositoryOp(0))
	b.Apply(explore.Event{Kind: explore.Untagged})
	b.Release(untagged)
	b.Apply(explore.Event{Kind: explore.Untagged})
	b.Release(held)
	f, g := b.Start(repositoryOp(0)), b.Start(repositoryOp(0))
	b.Release(f)
	b.Release(g)
	return b.Schedule()
}

// TestExploreReplaysFixedCacheSchedules replays the review's schedules and pins every actor's
// statuses on the wire for the code and for main, the charges per credential and the class
// occurrences, and runs every check of TestExploreRepositoryReads on each. In conformance mode, on
// main's code, it pins main's statuses as main's code measures them.
func TestExploreReplaysFixedCacheSchedules(t *testing.T) {
	t.Parallel()
	for _, fixed := range fixedCases() {
		t.Run(fixed.name, func(t *testing.T) {
			t.Parallel()
			s := fixed.schedule
			s.Name = fixed.name
			failures, tally, head, main := exploreOne(t, s)
			if fixed.wire != nil {
				fixed.wire(t, head)
			}
			if len(failures) > 0 {
				reportExplore(t, s, failures)
			}
			wantHead, wantHeadCounts := fixed.head, fixed.headCounts
			if *exploreMode == "conformance" {
				wantHead, wantHeadCounts = fixed.main, fixed.mainCounts
			}
			if got := explore.Statuses(head); !equalMaps(got, wantHead) {
				t.Errorf("%s: head statuses %v, want %v", fixed.name, got, wantHead)
			}
			if got := explore.Statuses(main); !equalMaps(got, fixed.main) {
				t.Errorf("%s: main statuses %v, want %v", fixed.name, got, fixed.main)
			}
			if got := explore.Counts(head); !equalMaps(got, wantHeadCounts) {
				t.Errorf("%s: head charged/total %v, want %v", fixed.name, got, wantHeadCounts)
			}
			if got := explore.Counts(main); !equalMaps(got, fixed.mainCounts) {
				t.Errorf("%s: main charged/total %v, want %v", fixed.name, got, fixed.mainCounts)
			}
			if *exploreMode != "conformance" && tally.Matched[explore.ClassS2] != fixed.s2 {
				t.Errorf("%s: classes matched %v, want %s %d", fixed.name, tally.Matched, explore.ClassS2, fixed.s2)
			}
			for actor, verdict := range head.Verdicts {
				if op, view := opOfSchedule(s, actor), main.Views[actor]; interpretExplore(op, view) != verdict {
					t.Errorf("%s: actor %d verdict %s, main's %s", fixed.name, actor, verdict, interpretExplore(op, view))
				}
			}
		})
	}
}

func opOfSchedule(s explore.Schedule, actor int) explore.Op {
	for _, e := range s.Events {
		if e.Kind == explore.Start && e.Actor == actor {
			return e.Op
		}
	}
	return explore.Op{}
}

func equalMaps[K comparable](a, b map[K]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}
