package delivery

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestARateLimitAfterACommitReadEndsTheRepositoryForThePass: in one pass, the compare of
// acme/widgets#1 with its first candidate deploy answers 404 while the repository holds that
// deploy's commit, so the pair's failure is the pull request's own: #1's turn ends and is recorded
// (attribution_tried_at). Then acme/widgets#2's first candidate is the same deploy, and its
// compare is refused for GitHub's rate limit. The pass already read the deploy's commit, but that
// read says nothing of a limit GitHub puts on the repository after it: the failure is the
// repository's, so #2's turn is not recorded and the pass asks nothing more about acme/widgets, not
// even #3, whose compare would answer. Both pull requests of acme/gadgets, the second listed after
// #2, are attributed in the same pass.
func TestARateLimitAfterACommitReadEndsTheRepositoryForThePass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	held, later, gadgets := commitNumbered(1), commitNumbered(2), commitNumbered(3)
	pairFails, limited, answerable := commitNumbered(101), commitNumbered(102), commitNumbered(103)
	fake := newFakeGitHub(t)
	var mu sync.Mutex
	asked := map[string]int{}
	fake.handle("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		mu.Lock()
		asked[repo+" "+base+"..."+head]++
		mu.Unlock()
		switch {
		case base == held && head == pairFails:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		case base == held && head == limited:
			w.Header().Set("X-Ratelimit-Remaining", "0")
			w.Header().Set("X-Ratelimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for installation ID 1."}`)
		case base == held && head == answerable, base == gadgets:
			body, err := os.ReadFile(filepath.Join("..", "githubapp", "testdata", answerBehind))
			if err != nil {
				t.Errorf("read %s: %v", answerBehind, err)
			}
			_, _ = w.Write(body)
		default:
			t.Errorf("the compare of %s %s was asked, which the test does not answer", repo, r.PathValue("basehead"))
			w.WriteHeader(http.StatusNotFound)
		}
	})
	commitReads := map[string]int{}
	fake.handle("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		commitReads[r.PathValue("owner")+"/"+r.PathValue("repo")+" "+r.PathValue("sha")]++
		mu.Unlock()
		_, _ = io.WriteString(w, r.PathValue("sha"))
	})
	rig := &attributionRig{ctx: ctx, pool: pool, r: NewReconcile(pool, fake.newTestClient(), events.NewBroker(), unrenamed())}

	merged := time.Now().Add(-48 * time.Hour)
	rig.merged(t, "acme/widgets", 1, pairFails, merged)
	rig.merged(t, "acme/widgets", 2, limited, merged.Add(time.Second))
	rig.merged(t, "acme/widgets", 3, answerable, merged.Add(2*time.Second))
	rig.deployed(t, "acme/widgets", "renderer", held, merged.Add(time.Hour))
	rig.deployed(t, "acme/widgets", "renderer", later, merged.Add(2*time.Hour))
	rig.merged(t, "acme/gadgets", 1, commitNumbered(201), merged.Add(-time.Second))
	rig.merged(t, "acme/gadgets", 2, commitNumbered(202), merged.Add(3*time.Second))
	shipped := rig.deployed(t, "acme/gadgets", "renderer", gadgets, merged.Add(time.Hour))

	rig.pass(t)
	ended := turnsEnded(t, rig)
	if _, stamped := ended[1]; !stamped {
		t.Errorf("acme/widgets#1 has no attribution_tried_at: its compare answered 404 while the repository holds %s, a failure of the pull request's own", held)
	}
	if at, stamped := ended[2]; stamped {
		t.Errorf("acme/widgets#2's turn ended at %v with no holder, want no record: GitHub refused its compare for a rate limit, a failure of the repository", at)
	}
	mu.Lock()
	want := map[string]int{
		"acme/widgets " + held + "..." + pairFails:              1,
		"acme/widgets " + held + "..." + limited:                1,
		"acme/gadgets " + gadgets + "..." + commitNumbered(201): 1,
		"acme/gadgets " + gadgets + "..." + commitNumbered(202): 1,
	}
	if len(asked) != len(want) {
		t.Errorf("the pass asked the compares %v, want %v: nothing more of acme/widgets after the rate limit", asked, want)
	}
	for pair, n := range want {
		if asked[pair] != n {
			t.Errorf("the pass asked the compare %s %d times, want %d (asked: %v)", pair, asked[pair], n, asked)
		}
	}
	if reads := commitReads["acme/widgets "+held]; reads != 1 || len(commitReads) != 1 {
		t.Errorf("the pass read the commits %v, want acme/widgets's %s once", commitReads, held)
	}
	mu.Unlock()
	for number := 2; number <= 3; number++ {
		if got := rig.deployOf(t, "acme/widgets", number); got != 0 {
			t.Errorf("acme/widgets#%d is deployed by %d after a pass GitHub refused for a rate limit before its turn, want none", number, got)
		}
	}
	for number := 1; number <= 2; number++ {
		if got := rig.deployOf(t, "acme/gadgets", number); got != shipped {
			t.Errorf("acme/gadgets#%d is deployed by %d, want %d: a rate limit on acme/widgets holds back no other repository", number, got, shipped)
		}
	}
	var stored int
	if err := pool.QueryRow(ctx, `select count(*) from commit_holds where commit_sha = $1`, held).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Errorf("%d answers of the deploy at %s are stored, want none: GitHub answered no pair of it", stored, held)
	}
}

// TestACompareThatFailsForTheRepositoryEndsItsWorkForThePass: a compare GitHub refuses for a
// reason of the repository ends the pass's work on the repository whatever the pass has read of
// the deploy's commit, and records no turn. A 403 that is no rate limit says the App cannot read
// the repository, though an earlier turn of the pass read the commit (acme/widgets#1's compare
// answered 404, a failure of the pair, and the read found the commit). A 502 is GitHub's own
// failure, and the pass reads no commit for it. Either way the pull request whose compare failed
// and the later one of acme/widgets are asked nothing more and not recorded, and both pull
// requests of acme/gadgets, the second listed after the failure, are attributed.
func TestACompareThatFailsForTheRepositoryEndsItsWorkForThePass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// readFirst is whether acme/widgets#1's compare fails for the pair first, so the pass has
		// read the deploy's commit before the compare that fails for the repository.
		readFirst bool
		fail      func(w http.ResponseWriter)
	}{
		{name: "a 403 that is no rate limit after the commit's read", readFirst: true, fail: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
		}},
		{name: "a 502 before any read of the commit", readFirst: false, fail: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusBadGateway)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			held, later, gadgets := commitNumbered(1), commitNumbered(2), commitNumbered(3)
			pairFails, failing, answerable := commitNumbered(101), commitNumbered(102), commitNumbered(103)
			fake := newFakeGitHub(t)
			var mu sync.Mutex
			asked, commitReads := map[string]int{}, map[string]int{}
			fake.handle("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
				repo := r.PathValue("owner") + "/" + r.PathValue("repo")
				base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
				mu.Lock()
				asked[repo+" "+base+"..."+head]++
				mu.Unlock()
				switch {
				case base == held && head == pairFails:
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				case base == held && head == failing:
					tc.fail(w)
				case base == held && head == answerable, base == gadgets:
					body, err := os.ReadFile(filepath.Join("..", "githubapp", "testdata", answerBehind))
					if err != nil {
						t.Errorf("read %s: %v", answerBehind, err)
					}
					_, _ = w.Write(body)
				default:
					t.Errorf("the compare of %s %s was asked, which the test does not answer", repo, r.PathValue("basehead"))
					w.WriteHeader(http.StatusNotFound)
				}
			})
			fake.handle("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				commitReads[r.PathValue("owner")+"/"+r.PathValue("repo")+" "+r.PathValue("sha")]++
				mu.Unlock()
				_, _ = io.WriteString(w, r.PathValue("sha"))
			})
			rig := &attributionRig{ctx: ctx, pool: pool, r: NewReconcile(pool, fake.newTestClient(), events.NewBroker(), unrenamed())}

			merged := time.Now().Add(-48 * time.Hour)
			failed := 1
			if tc.readFirst {
				rig.merged(t, "acme/widgets", 1, pairFails, merged)
				failed = 2
			}
			rig.merged(t, "acme/widgets", failed, failing, merged.Add(time.Second))
			rig.merged(t, "acme/widgets", failed+1, answerable, merged.Add(2*time.Second))
			rig.deployed(t, "acme/widgets", "renderer", held, merged.Add(time.Hour))
			rig.deployed(t, "acme/widgets", "renderer", later, merged.Add(2*time.Hour))
			rig.merged(t, "acme/gadgets", 1, commitNumbered(201), merged.Add(-time.Second))
			rig.merged(t, "acme/gadgets", 2, commitNumbered(202), merged.Add(3*time.Second))
			shipped := rig.deployed(t, "acme/gadgets", "renderer", gadgets, merged.Add(time.Hour))

			rig.pass(t)
			ended := turnsEnded(t, rig)
			if at, stamped := ended[failed]; stamped {
				t.Errorf("acme/widgets#%d's turn ended at %v with no holder, want no record: its compare failed for a reason of the repository", failed, at)
			}
			wantEnded := 0
			if tc.readFirst {
				wantEnded = 1
				if _, stamped := ended[1]; !stamped {
					t.Errorf("acme/widgets#1 has no attribution_tried_at: its compare answered 404 while the repository holds %s, a failure of the pull request's own", held)
				}
			}
			if len(ended) != wantEnded {
				t.Errorf("the turns of acme/widgets recorded are %v, want %d", ended, wantEnded)
			}
			mu.Lock()
			want := map[string]int{
				"acme/widgets " + held + "..." + failing:                1,
				"acme/gadgets " + gadgets + "..." + commitNumbered(201): 1,
				"acme/gadgets " + gadgets + "..." + commitNumbered(202): 1,
			}
			wantReads := 0
			if tc.readFirst {
				want["acme/widgets "+held+"..."+pairFails] = 1
				wantReads = 1
			}
			if len(asked) != len(want) {
				t.Errorf("the pass asked the compares %v, want %v: nothing more of acme/widgets after the failure of the repository", asked, want)
			}
			for pair, n := range want {
				if asked[pair] != n {
					t.Errorf("the pass asked the compare %s %d times, want %d (asked: %v)", pair, asked[pair], n, asked)
				}
			}
			reads := 0
			for _, n := range commitReads {
				reads += n
			}
			if reads != wantReads || commitReads["acme/widgets "+held] != wantReads {
				t.Errorf("the pass read the commits %v, want acme/widgets's %s read %d times: a compare that fails for the repository asks for no read", commitReads, held, wantReads)
			}
			mu.Unlock()
			for number := failed; number <= failed+1; number++ {
				if got := rig.deployOf(t, "acme/widgets", number); got != 0 {
					t.Errorf("acme/widgets#%d is deployed by %d after a compare that failed for the repository, want none", number, got)
				}
			}
			for number := 1; number <= 2; number++ {
				if got := rig.deployOf(t, "acme/gadgets", number); got != shipped {
					t.Errorf("acme/gadgets#%d is deployed by %d, want %d: a failure of acme/widgets holds back no other repository", number, got, shipped)
				}
			}
		})
	}
}
