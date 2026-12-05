package delivery

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/githubcaptures"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// retentionBranchStandIn is a stand-in GitHub for the retention's default-branch reads, built
// from the answers captured from GitHub (githubcaptures): the repository, its default branch's
// ref and the comparison of two commits. What each read answers is the test's to set between
// reads, as a merge, a force push or a person's choice of another default branch would change it.
type retentionBranchStandIn struct {
	mu sync.Mutex
	// branches are the default branch's name each repository read answers, in turn; the last one
	// answers every read after it.
	branches []string
	// tips are the tip each ref read answers, in turn, the last one every read after it.
	tips []string
	// compares is the status of each comparison "<branch side>...<commit>", or an HTTP status
	// code as a string ("404", "502") for a comparison GitHub refuses.
	compares map[string]string
	// refused is an HTTP status a read of that kind ("repository", "ref") answers instead.
	refused map[string]int

	repositoryReads, refReads, compareReads atomic.Int64
}

func (s *retentionBranchStandIn) next(list *[]string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	value := (*list)[0]
	if len(*list) > 1 {
		*list = (*list)[1:]
	}
	return value
}

func (s *retentionBranchStandIn) refusal(kind string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused[kind]
}

func (s *retentionBranchStandIn) serve(t *testing.T, fake *fakeGitHub) {
	repository := githubcaptures.Capture(t, "repository.http")
	ref := githubcaptures.Capture(t, "ref-main.http")
	comparisons := map[string]githubcaptures.Answer{
		"identical": githubcaptures.Capture(t, "compare-identical.http"),
		"behind":    githubcaptures.Capture(t, "compare-behind.http"),
		"diverged":  githubcaptures.Capture(t, "compare-diverged.http"),
	}
	refuse := func(w http.ResponseWriter, status int) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"message":"` + http.StatusText(status) + `"}`))
	}
	fake.handle("GET /repos/cybermonklabs/legion", func(w http.ResponseWriter, _ *http.Request) {
		s.repositoryReads.Add(1)
		if status := s.refusal("repository"); status != 0 {
			refuse(w, status)
			return
		}
		body := repository.Object(t)
		body["default_branch"] = s.next(&s.branches)
		repository.WithBody(t, body).Serve(w)
	})
	fake.handle("GET /repos/cybermonklabs/legion/git/ref/heads/{branch}", func(w http.ResponseWriter, r *http.Request) {
		s.refReads.Add(1)
		if status := s.refusal("ref"); status != 0 {
			refuse(w, status)
			return
		}
		body := ref.Object(t)
		body["ref"] = "refs/heads/" + r.PathValue("branch")
		object := body["object"].(map[string]any)
		object["sha"] = s.next(&s.tips)
		ref.WithBody(t, body).Serve(w)
	})
	fake.handle("GET /repos/cybermonklabs/legion/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		s.compareReads.Add(1)
		s.mu.Lock()
		status, known := s.compares[r.PathValue("basehead")]
		s.mu.Unlock()
		switch {
		case !known:
			t.Errorf("the reads compared %s, which the row does not answer", r.PathValue("basehead"))
			refuse(w, http.StatusNotFound)
		case status == "404":
			refuse(w, http.StatusNotFound)
		case status == "502":
			refuse(w, http.StatusBadGateway)
		case status == "ahead":
			body := comparisons["diverged"].Object(t)
			body["status"], body["behind_by"] = "ahead", 0
			comparisons["diverged"].WithBody(t, body).Serve(w)
		default:
			comparisons[status].Serve(w)
		}
	})
}

// branchCommitRows counts the branch_commits rows, which the retention's reads never write.
func branchCommitRows(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from branch_commits`).Scan(&rows); err != nil {
		t.Fatalf("count branch_commits: %v", err)
	}
	return rows
}

// The retention's reads of a repository's default branch ask GitHub each time, whatever a stored
// "no" says of the commit, and store nothing. The branch moved only forward where both reads
// name one branch and the second tip carries the first, identical or behind; another name, or a
// second tip that does not carry the first (ahead, diverged: a force push), tells nothing of any
// commit. Where it moved only forward, a commit the second tip carries is on the default branch,
// and one it does not carry (ahead, diverged) was off it. A refused read of the repository, of the
// ref or of a comparison, a 404 as much as a 502, tells nothing.
func TestTheRetentionBranchReadsTakeTheDefaultBranchMovingOnlyForward(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	const (
		repo = "cybermonklabs/legion"
		t1   = "5bf11def71b2c01ad35b33a5194898251869bf70"
		t2   = "6c0ffee000000000000000000000000000000002"
		push = "7f0ced0000000000000000000000000000000003"
		old  = "655c3613a8b6a39dd1d8d6277e9902979b6af3e1"
		off  = "044d78a547e372dda26165a115bbe68ae2475eca"
		gone = "8badf00d00000000000000000000000000000004"
	)
	// A stored "no" for the commit the second tip carries, written a minute ago, which Branches
	// would believe for BranchCommitStaleAfter: the reads ask GitHub anyway.
	if err := writeBranchCommit(ctx, pool, repo, "main", old, false, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("store a branch_commits no: %v", err)
	}
	stored := branchCommitRows(t, ctx, pool)

	for _, row := range []struct {
		name    string
		standIn *retentionBranchStandIn
		forward bool
		commits map[string]DefaultBranchAnswer
	}{
		{
			name: "one tip at both reads",
			standIn: &retentionBranchStandIn{branches: []string{"main"}, tips: []string{t1},
				compares: map[string]string{t1 + "..." + t1: "identical", t1 + "..." + old: "behind", t1 + "..." + off: "diverged", t1 + "..." + push: "ahead"}},
			forward: true,
			commits: map[string]DefaultBranchAnswer{old: OnDefaultBranch, t1: OnDefaultBranch, off: OffDefaultBranch, push: OffDefaultBranch},
		},
		{
			name: "the branch moved forward between the reads",
			standIn: &retentionBranchStandIn{branches: []string{"main"}, tips: []string{t1, t2},
				compares: map[string]string{t2 + "..." + t1: "behind", t2 + "..." + old: "behind", t2 + "..." + off: "diverged"}},
			forward: true,
			commits: map[string]DefaultBranchAnswer{old: OnDefaultBranch, off: OffDefaultBranch},
		},
		{
			name: "a person chose another default branch between the reads",
			standIn: &retentionBranchStandIn{branches: []string{"main", "trunk"}, tips: []string{t1, t2},
				compares: map[string]string{}},
			commits: map[string]DefaultBranchAnswer{old: DefaultBranchCannotTell, off: DefaultBranchCannotTell},
		},
		{
			name: "the branch was force-pushed between the reads, ahead",
			standIn: &retentionBranchStandIn{branches: []string{"main"}, tips: []string{t1, push},
				compares: map[string]string{push + "..." + t1: "ahead"}},
			commits: map[string]DefaultBranchAnswer{old: DefaultBranchCannotTell, off: DefaultBranchCannotTell},
		},
		{
			name: "the branch was force-pushed between the reads, diverged",
			standIn: &retentionBranchStandIn{branches: []string{"main"}, tips: []string{t1, push},
				compares: map[string]string{push + "..." + t1: "diverged"}},
			commits: map[string]DefaultBranchAnswer{old: DefaultBranchCannotTell, off: DefaultBranchCannotTell},
		},
		{
			name:    "the repository read answers 404",
			standIn: &retentionBranchStandIn{branches: []string{"main"}, tips: []string{t1}, refused: map[string]int{"repository": http.StatusNotFound}},
			commits: map[string]DefaultBranchAnswer{off: DefaultBranchCannotTell},
		},
		{
			name:    "the ref read answers 502",
			standIn: &retentionBranchStandIn{branches: []string{"main"}, tips: []string{t1}, refused: map[string]int{"ref": http.StatusBadGateway}},
			commits: map[string]DefaultBranchAnswer{off: DefaultBranchCannotTell},
		},
		{
			name: "the comparison of the two tips answers 502",
			standIn: &retentionBranchStandIn{branches: []string{"main"}, tips: []string{t1, t2},
				compares: map[string]string{t2 + "..." + t1: "502"}},
			commits: map[string]DefaultBranchAnswer{off: DefaultBranchCannotTell},
		},
		{
			name: "the comparison of a commit answers 404 or 502",
			standIn: &retentionBranchStandIn{branches: []string{"main"}, tips: []string{t1},
				compares: map[string]string{t1 + "..." + t1: "identical", t1 + "..." + gone: "404", t1 + "..." + off: "502"}},
			forward: true,
			commits: map[string]DefaultBranchAnswer{gone: DefaultBranchCannotTell, off: DefaultBranchCannotTell},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := newFakeGitHub(t)
			standIn := row.standIn
			standIn.serve(t, fake)
			client := fake.newTestClient()

			bracket := OpenDefaultBranchBracket(ctx, client, repo)
			bracket.Close(ctx)
			if forward := bracket.Err() == nil; forward != row.forward {
				t.Fatalf("the branch moved only forward: %t (%v); want %t", forward, bracket.Err(), row.forward)
			}
			for sha, want := range row.commits {
				got, err := bracket.Commit(ctx, sha)
				if got != want {
					t.Errorf("Commit(%s) = %s (%v); want %s", sha, got, err, want)
				}
				if (got == DefaultBranchCannotTell) != (err != nil) {
					t.Errorf("Commit(%s) = %s with error %v; want an error exactly where it cannot tell", sha, got, err)
				}
			}
			if reads := standIn.repositoryReads.Load(); standIn.refused == nil && reads != 2 {
				t.Errorf("the bracket read the repository %d times; want twice, each asked of GitHub: a refused first read leaves nothing for the second to tell", reads)
			}
			if rows := branchCommitRows(t, ctx, pool); rows != stored {
				t.Errorf("branch_commits holds %d rows after the reads; want %d: the retention's reads store nothing", rows, stored)
			}
		})
	}

	t.Run("a bracket never closed tells nothing", func(t *testing.T) {
		fake := newFakeGitHub(t)
		standIn := &retentionBranchStandIn{branches: []string{"main"}, tips: []string{t1}, compares: map[string]string{}}
		standIn.serve(t, fake)
		bracket := OpenDefaultBranchBracket(ctx, fake.newTestClient(), repo)
		if got, err := bracket.Commit(ctx, off); got != DefaultBranchCannotTell || err == nil || !strings.Contains(err.Error(), "not closed") {
			t.Fatalf("Commit before Close = %s, %v; want cannot tell, naming the bracket not closed", got, err)
		}
	})
}
