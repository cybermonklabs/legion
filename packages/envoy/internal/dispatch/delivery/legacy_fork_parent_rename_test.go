package delivery

import (
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func serveParentHistory(t *testing.T, fake *fakeGitHub, number int, pull map[string]any, credited int, issue string) *atomic.Int32 {
	t.Helper()
	commits := pull["commits"].(int)
	all := make([]map[string]any, commits)
	for i := range all {
		sha, message := fmt.Sprintf("%040x", i+1), fmt.Sprintf("Step %d", i+1)
		if i == commits-1 {
			sha = pull["head"].(map[string]any)["sha"].(string)
		}
		if i == credited {
			message += "\n\nDispatch: " + issue
		}
		all[i] = map[string]any{"sha": sha, "commit": map[string]any{"message": message, "author": map[string]any{"date": "2026-12-10T05:00:00Z"}}}
	}
	page := func(r *http.Request, first, size int) (int, int, int) {
		asked, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil {
			asked = 1
		}
		start := min(first+(asked-1)*size, commits)
		return asked, start, min(start+size, commits)
	}
	reads, path := &atomic.Int32{}, "/repos/"+parentRepo+"/pulls/"+strconv.Itoa(number)
	fake.handle("GET /repos/"+forkRepo+"/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{pull})
	})
	fake.handle("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, pull)
	})
	fake.handle("GET "+path+"/commits", func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		asked, from, to := page(r, max(commits-250, 0), 100)
		if to < commits {
			githubtest.LinkNextPage(w, r, asked+1)
		}
		mustEncode(t, w, all[from:to])
	})
	fake.handle("GET /repos/"+parentRepo+"/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		_, from, to := page(r, 0, 250)
		mustEncode(t, w, map[string]any{"status": "ahead", "total_commits": commits, "commits": all[from:to]})
	})
	return reads
}

func TestALongMergedForkHeldHeadIsCreditedAfterItsParentWasRenamed(t *testing.T) {
	t.Parallel()
	for _, installed := range []bool{true, false} {
		for _, tc := range []struct {
			name    string
			number  int
			renamed bool
			keepIDs bool
		}{
			{"control: parent keeps its name, no ids", 2431, false, false},
			{"control: parent renamed, matching ids kept", 2432, true, true},
			{"parent renamed, no ids", 2433, true, false},
		} {
			t.Run("parent installed "+strconv.FormatBool(installed)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				issue := seedHeadIssue(t, ctx, pool, 7)
				fake := newFakeGitHub(t)
				if !installed {
					fake.answerInstallation(parentRepo, http.StatusNotFound)
				}
				serveForkOf(t, fake, forkRepo, parentRepo)
				head, merge := fmt.Sprintf("%040x", tc.number), fmt.Sprintf("%040x", tc.number+1)
				pull := parentPullJSON(tc.number, "the work", "topic", head, "closed")
				pull["merged"], pull["merged_at"], pull["merge_commit_sha"] = true, "2026-12-11T09:00:00Z", merge
				pull["updated_at"], pull["commits"] = "2026-12-11T09:00:00Z", 300
				pull["base"].(map[string]any)["sha"] = fmt.Sprintf("%040x", 0xba5e)
				reads := serveParentHistory(t, fake, tc.number, pull, 150, issue)
				client := fake.newTestClient()
				if written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, head, time.Now()); err != nil || written != 1 {
					t.Fatalf("the real fork read-through wrote %d rows, %v; want 1", written, err)
				}
				key, via := forkRepo, ""
				if !installed {
					key, via = parentRepo, forkRepo
				}
				row, stored := readParentRow(t, ctx, pool, key, tc.number)
				if !stored || row.readViaText() != via || creditedTo(row.issueKey) != issue || !row.complete {
					t.Fatalf("the read-through stored %+v (present %t), want %s credited to %s, read via %q", row, stored, key, issue, via)
				}
				if tag, err := pool.Exec(ctx, `update pull_request_heads set
					pull_repository_id = case when $3 then pull_repository_id end,
					pull_request_id = case when $3 then pull_request_id end,
					checked_at = null, attribution_rule = 0 where repo = $1 and number = $2`, key, tc.number, tc.keepIDs); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("leave (%s, %d) unread, keep ids %t: %d rows, %v", key, tc.number, tc.keepIDs, tag.RowsAffected(), err)
				}
				if tc.renamed {
					pull["base"].(map[string]any)["repo"] = repositoryJSON("upstream/renamed", testRepositoryID(parentRepo))
					pull["html_url"] = fmt.Sprintf("https://github.com/upstream/renamed/pull/%d", tc.number)
				}
				reconcile := NewReconcile(pool, client, nil, NewAttributor())
				pass := func() {
					t.Helper()
					var err error
					if installed {
						err = reconcile.reconcilePullRequestHeads(ctx, time.Now())
					} else {
						err = reconcile.ReadParentPullRequests(ctx, time.Now())
					}
					if err != nil {
						t.Fatalf("refresh the real fork read-through: %v", err)
					}
				}
				pass()
				row, stored = readParentRow(t, ctx, pool, key, tc.number)
				if !stored || row.state != "merged" || creditedTo(row.issueKey) != issue || row.source != string(sourceCommitMessage) || !row.complete || row.checkedAt == nil {
					t.Errorf("after the first pass (%s, %d) = %+v (present %t), want merged, credited to %s by its commit trailer, complete and read", key, tc.number, row, stored, issue)
				}
				before := reads.Load()
				pass()
				if got := reads.Load() - before; got != 0 {
					t.Errorf("the next pass made %d reads of #%d, want none", got, tc.number)
				}
			})
		}
	}
}
