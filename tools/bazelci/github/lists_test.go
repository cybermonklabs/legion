package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestWorkflowRunsReadsAnIntervalOfMoreThanOneQueryListsInParts lists 2,500 runs, one every 36
// seconds over 25 hours, from a server that, as GitHub does, lists at most 1,000 runs of a query
// whatever its total_count.
func TestWorkflowRunsReadsAnIntervalOfMoreThanOneQueryListsInParts(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	const runs = 2500
	created := func(id int) time.Time { return start.Add(time.Duration(id) * 36 * time.Second) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lo, hi, ok := strings.Cut(r.URL.Query().Get("created"), "..")
		from, errFrom := time.Parse(time.RFC3339, lo)
		last, errLast := time.Parse(time.RFC3339, hi)
		if !ok || errFrom != nil || errLast != nil || r.URL.Path != "/repos/o/r/actions/workflows/ci.yaml/runs" {
			t.Errorf("%s created %q", r.URL.Path, r.URL.Query().Get("created"))
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		var matched []map[string]any
		for id := range runs {
			if at := created(id); !at.Before(from) && !at.After(last) {
				matched = append(matched, map[string]any{"id": id + 1, "created_at": at.Format(time.RFC3339)})
			}
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		listed := matched[:min(len(matched), 1000)]
		lo2, hi2 := min((page-1)*100, len(listed)), min(page*100, len(listed))
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(matched), "workflow_runs": listed[lo2:hi2]})
	}))
	t.Cleanup(server.Close)
	c := NewClient(server.URL, "o/r", "")
	got, err := c.WorkflowRuns(context.Background(), "ci.yaml", start, start.Add(25*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for _, r := range got {
		seen[r.ID] = true
	}
	if len(got) != runs || len(seen) != runs {
		t.Errorf("%d runs listed, %d of them distinct; want each of %d once", len(got), len(seen), runs)
	}
	// The control: an interval that holds the first 1,000 runs alone needs one query's pages.
	if few, err := c.WorkflowRuns(context.Background(), "ci.yaml", start, created(1000)); err != nil || len(few) != 1000 {
		t.Errorf("the first 1,000: %d runs, %v", len(few), err)
	}
}

// artifactServer lists n artifacts named name, newest first, one an hour back from newest.
func artifactServer(t *testing.T, name string, n int, newest time.Time) (*Client, *int) {
	t.Helper()
	var mu sync.Mutex
	pages := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		if r.URL.Path != "/repos/o/r/actions/artifacts" || r.URL.Query().Get("name") != name || size < 1 || size > 100 {
			t.Errorf("%s?%s", r.URL.Path, r.URL.RawQuery)
		}
		mu.Lock()
		pages++
		mu.Unlock()
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var list []map[string]any
		for i := (page - 1) * size; i < min(page*size, n); i++ {
			list = append(list, map[string]any{"id": n - i, "name": name, "created_at": newest.Add(-time.Duration(i) * time.Hour).Format(time.RFC3339),
				"digest": fmt.Sprintf("sha256:%064d", n-i), "workflow_run": map[string]any{"id": 1000 + n - i, "head_branch": "main", "repository_id": 7, "head_repository_id": 7}})
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": n, "artifacts": list})
	}))
	t.Cleanup(server.Close)
	return NewClient(server.URL, "o/r", ""), &pages
}

func TestNamedArtifactsReadsUntilAWholePageIsOlderThanItsStartByTheMargin(t *testing.T) {
	t.Parallel()
	newest := time.Date(2026, 12, 18, 23, 0, 0, 0, time.UTC)
	c, pages := artifactServer(t, "ci-results-1", 500, newest)
	got, err := c.NamedArtifacts(context.Background(), "ci-results-1", newest.Add(-150*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// Page 2 runs to 199 hours back, and its newest 100 hours back is inside the margin; page 3
	// is wholly older than 156 hours: three pages a walk, and two walks.
	if len(got.Artifacts) != 151 || *pages != 6 || got.Disorder != 0 {
		t.Errorf("%d artifacts in %d pages, disorder %s; want the 151 created since the start, from 3 pages in each of 2 walks, in order", len(got.Artifacts), *pages, got.Disorder)
	}
	a := got.Artifacts[0]
	if a.Digest != fmt.Sprintf("sha256:%064d", 500) || a.WorkflowRun.ID != 1500 || a.WorkflowRun.HeadBranch != "main" || a.WorkflowRun.HeadRepositoryID != 7 || a.WorkflowRun.RepositoryID != 7 {
		t.Errorf("the newest artifact: %+v, want its digest and its run's identity", a)
	}
}

// listServer answers a name listing from pages, a function of the walk's number (from 0) and the
// page's, and counts total for each.
func listServer(t *testing.T, total int, pages func(walk, page int) []map[string]any) *Client {
	t.Helper()
	var mu sync.Mutex
	walk := -1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		mu.Lock()
		if page == 1 {
			walk++
		}
		n := walk
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"total_count": total, "artifacts": pages(n, page)})
	}))
	t.Cleanup(server.Close)
	return NewClient(server.URL, "o/r", "")
}

// artifactsAt are artifacts named ci-results-1 with ids from id down, each created at its time.
func artifactsAt(id int, times ...time.Time) []map[string]any {
	var list []map[string]any
	for i, at := range times {
		list = append(list, map[string]any{"id": id - i, "name": "ci-results-1", "created_at": at.Format(time.RFC3339), "digest": "sha256:" + strings.Repeat("0", 64)})
	}
	return list
}

func repeat(n int, at time.Time) []time.Time {
	times := make([]time.Time, n)
	for i := range times {
		times[i] = at
	}
	return times
}

// An artifact of the window can sit on the page after a page that reaches before the start, since
// GitHub lists by id: a walk reads on until a whole page is older than the start by the margin, and
// says how much newer than an earlier page's oldest the artifact was.
func TestAnInWindowArtifactAfterAPageThatReachesBeforeTheStartIsListed(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		late         time.Duration
		listed       int
		disorder     time.Duration
		overTheBound bool
	}{
		"3h newer":   {2 * time.Hour, 1, 3 * time.Hour, false},
		"4h newer":   {3 * time.Hour, 1, 4 * time.Hour, true},
		"in the old": {-7 * time.Hour, 0, 0, false},
	} {
		// Page 1: 100 artifacts an hour before the start. Page 2: one created late after the start.
		client := listServer(t, 101, func(_, page int) []map[string]any {
			if page == 1 {
				return artifactsAt(200, repeat(100, since.Add(-time.Hour))...)
			}
			return artifactsAt(100, since.Add(c.late))
		})
		got, err := client.NamedArtifacts(context.Background(), "ci-results-1", since)
		if err != nil || len(got.Artifacts) != c.listed || got.Disorder != max(c.disorder, 0) || (got.Disorder > ListingDisorderLimit) != c.overTheBound {
			t.Errorf("%s: %d artifacts, disorder %s, %v; want %d, disorder %s", name, len(got.Artifacts), got.Disorder, err, c.listed, c.disorder)
		}
	}
}

func TestANamedListThatEndsShortOfWhatGitHubCountsIsAnError(t *testing.T) {
	t.Parallel()
	newest := time.Date(2026, 12, 18, 23, 0, 0, 0, time.UTC)
	// GitHub counts 500 and answers 200: every later page is empty, as a capped list is.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var list []map[string]any
		for i := (page - 1) * 100; i < min(page*100, 200); i++ {
			list = append(list, map[string]any{"id": 500 - i, "name": "ci-results-1", "created_at": newest.Add(-time.Duration(i) * time.Hour).Format(time.RFC3339)})
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": 500, "artifacts": list})
	}))
	t.Cleanup(server.Close)
	_, err := NewClient(server.URL, "o/r", "").NamedArtifacts(context.Background(), "ci-results-1", newest.Add(-300*time.Hour))
	if err == nil || !strings.Contains(err.Error(), "ended at 200 distinct of the 500 artifacts") {
		t.Errorf("a capped list: %v, want an error naming where it ended", err)
	}
	// Page 2 repeats 7 ids of page 1 in place of 7 others.
	since := newest.Add(-300 * time.Hour)
	repeats := listServer(t, 107, func(_, page int) []map[string]any {
		if page == 1 {
			return artifactsAt(1000, repeat(100, newest)...)
		}
		return artifactsAt(1000, repeat(7, newest)...)
	})
	if _, err := repeats.NamedArtifacts(context.Background(), "ci-results-1", since); err == nil || !strings.Contains(err.Error(), "ended at 100 distinct of the 107") {
		t.Errorf("a list that repeats 7 ids: %v, want an error naming 100 distinct of 107", err)
	}
	whole, _ := artifactServer(t, "ci-results-1", 50, newest)
	if got, err := whole.NamedArtifacts(context.Background(), "ci-results-1", since); err != nil || len(got.Artifacts) != 50 {
		t.Errorf("a whole list newer than its start: %d artifacts, %v; want all 50", len(got.Artifacts), err)
	}
}

// A deletion during a walk shifts the later pages up, so that walk skips the artifact that moved
// onto a page it had read, and gives one that is gone. The walks after it disagree with it, and
// since an artifact one walk gave is gone, the list is an error, which the next reading walks again.
// A walk that alone lacked an artifact is settled by the next pair; a list that never settles is
// an error.
func TestEachNameIsWalkedTwiceAndAnArtifactThatVanishesIsAnError(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	in := since.Add(time.Hour)
	// Walk 0 reads page 1 (ids 300..201), then id 250 is deleted: page 1 becomes 300..200 without
	// 250, and page 2 199..101, so walk 0 never lists 200.
	shifted := func(walk, page int) []map[string]any {
		var list []map[string]any
		switch {
		case page == 1 && walk == 0:
			for id := 300; id > 200; id-- {
				list = append(list, artifactsAt(id, in)...)
			}
		case page == 1:
			for id := 300; id >= 200; id-- {
				if id != 250 {
					list = append(list, artifactsAt(id, in)...)
				}
			}
		default:
			for id := 199; id > 100; id-- {
				list = append(list, artifactsAt(id, in)...)
			}
		}
		return list
	}
	got, err := listServer(t, 199, shifted).NamedArtifacts(context.Background(), "ci-results-1", since)
	if err == nil || !strings.Contains(err.Error(), "1 artifacts created between") || !strings.Contains(err.Error(), "that an earlier walk gave are gone") {
		t.Errorf("a deletion during the first walk: %d artifacts, %v; want an error naming the artifact gone", len(got.Artifacts), err)
	}
	// A walk that alone lacks one artifact is tried again, and the pair after it settles the list.
	lacking := listServer(t, 50, func(walk, page int) []map[string]any {
		var list []map[string]any
		for id := 50; id > 0; id-- {
			if walk != 1 || id != 30 {
				list = append(list, artifactsAt(id, in)...)
			}
		}
		return list
	})
	if got, err := lacking.NamedArtifacts(context.Background(), "ci-results-1", since); err != nil || len(got.Artifacts) != 50 {
		t.Errorf("a walk that lacked one artifact once: %d artifacts, %v; want all 50 from the settled pair", len(got.Artifacts), err)
	}
	// Every second walk lacks one: the list never settles.
	unsettled := listServer(t, 50, func(walk, page int) []map[string]any {
		var list []map[string]any
		for id := 50; id > 0; id-- {
			if walk%2 == 0 || id != 30 {
				list = append(list, artifactsAt(id, in)...)
			}
		}
		return list
	})
	if _, err := unsettled.NamedArtifacts(context.Background(), "ci-results-1", since); err == nil || !strings.Contains(err.Error(), "the listing did not settle") {
		t.Errorf("a list whose walks never agree: %v, want an error saying it did not settle", err)
	}
}

// What every walk gave counts: the disorder a walk saw before a retry is the listing's even when
// the settled pair saw less, and an artifact of the window that an unsettled walk gave must be in
// the settled pair.
func TestEveryWalkCountsTowardTheListing(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	// Walk 0 lists an old artifact (id 1001, 5 hours before the start) on page 1 and report 500,
	// an hour after the start, on page 2: 6 hours newer. Walk 1 lacks page 2, so the pair is tried
	// again; walks 2 and 3 list 1001 an hour before the start, and settle 2 hours apart.
	retried := listServer(t, 101, func(walk, page int) []map[string]any {
		if page == 1 {
			times := repeat(100, since.Add(-time.Hour))
			if walk == 0 {
				times[99] = since.Add(-5 * time.Hour)
			}
			return artifactsAt(1100, times...)
		}
		if walk == 1 {
			return nil
		}
		return artifactsAt(500, since.Add(time.Hour))
	})
	got, err := retried.NamedArtifacts(context.Background(), "ci-results-1", since)
	if err != nil || len(got.Artifacts) != 1 || got.Disorder != 6*time.Hour {
		t.Errorf("a retried listing: %d artifacts, disorder %s, %v; want report 500 and walk 0's disorder of 6h", len(got.Artifacts), got.Disorder, err)
	}
	// Walk 0 is unsettled (51 distinct ids of 50 counted) and gives id 99, which no later walk gives.
	in := since.Add(time.Hour)
	vanished := listServer(t, 50, func(walk, page int) []map[string]any {
		list := artifactsAt(50, repeat(50, in)...)
		if walk == 0 {
			list = append(artifactsAt(99, in), list...)
		}
		return list
	})
	if _, err := vanished.NamedArtifacts(context.Background(), "ci-results-1", since); err == nil || !strings.Contains(err.Error(), "that an earlier walk gave are gone") {
		t.Errorf("an artifact only an unsettled walk gave: %v, want an error naming it gone", err)
	}
}

func TestTheFirstAnswersRateHeadersAreKept(t *testing.T) {
	t.Parallel()
	remaining := 1000
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remaining--
		w.Header().Set("X-RateLimit-Limit", "1000")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
		json.NewEncoder(w).Encode(map[string]any{"id": 5})
	}))
	t.Cleanup(server.Close)
	client := NewClient(server.URL, "o/r", "")
	if _, ok := client.First(); ok {
		t.Fatal("a client that asked nothing has a first answer")
	}
	for range 3 {
		if _, err := client.Run(context.Background(), 5); err != nil {
			t.Fatal(err)
		}
	}
	if first, ok := client.First(); !ok || first.Limit != 1000 || first.Remaining != 999 {
		t.Errorf("first answer %+v, %v; want limit 1,000 and 999 remaining", first, ok)
	}
}

func TestADownloadIsHeldToItsListedDigest(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("abc")) }))
	t.Cleanup(server.Close)
	c := NewClient(server.URL, "o/r", "")
	abc := "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	for name, d := range map[string]struct {
		digest, want string
	}{
		"its digest":       {abc, ""},
		"another digest":   {"sha256:" + strings.Repeat("0", 64), "its archive's SHA-256 is ba7816bf"},
		"no listed digest": {"", "its listing gives no sha256 digest"},
	} {
		err := c.Download(context.Background(), Artifact{ID: 1, Name: "a", SizeInBytes: 3, Digest: d.digest}, filepath.Join(t.TempDir(), "a.zip"))
		if (d.want == "" && err != nil) || (d.want != "" && (err == nil || !strings.Contains(err.Error(), d.want))) {
			t.Errorf("%s: %v, want %q", name, err, d.want)
		}
	}
}

func TestBranchCommitsListsEveryPage(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	until := since.Add(7 * 24 * time.Hour)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/repos/o/r/commits" || q.Get("sha") != "main" || q.Get("since") != since.Format(time.RFC3339) || q.Get("until") != until.Format(time.RFC3339) {
			t.Errorf("%s?%s", r.URL.Path, r.URL.RawQuery)
		}
		page, _ := strconv.Atoi(q.Get("page"))
		var list []map[string]any
		for i := (page - 1) * 100; i < min(page*100, 230); i++ {
			list = append(list, map[string]any{"sha": fmt.Sprintf("%040d", i), "commit": map[string]any{"committer": map[string]any{"date": since.Format(time.RFC3339)}}})
		}
		json.NewEncoder(w).Encode(list)
	}))
	t.Cleanup(server.Close)
	got, err := NewClient(server.URL, "o/r", "").BranchCommits(context.Background(), "main", since, until)
	if err != nil || len(got) != 230 || got[229] != fmt.Sprintf("%040d", 229) {
		t.Errorf("%d commits, %v; want all 230", len(got), err)
	}
}

// TestARateLimitedReadWaitsAsGitHubSaysAndTriesAgain answers a read with GitHub's two forms of a
// spent budget, then with the answer.
func TestARateLimitedReadWaitsAsGitHubSaysAndTriesAgain(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	now := reset.Add(-90 * time.Second)
	for _, c := range []struct {
		name   string
		header map[string]string
		status int
		want   time.Duration
	}{
		{"retry-after", map[string]string{"Retry-After": "7"}, http.StatusTooManyRequests, 7 * time.Second},
		{"spent primary budget", map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(reset.Unix(), 10)}, http.StatusForbidden, 90 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					for k, v := range c.header {
						w.Header().Set(k, v)
					}
					http.Error(w, `{"message": "API rate limit exceeded"}`, c.status)
					return
				}
				w.Header().Set("X-RateLimit-Limit", "15000")
				w.Header().Set("X-RateLimit-Remaining", "14000")
				json.NewEncoder(w).Encode(map[string]any{"id": 5})
			}))
			t.Cleanup(server.Close)
			client := NewClient(server.URL, "o/r", "")
			var waited []time.Duration
			client.now = func() time.Time { return now }
			client.sleep = func(_ context.Context, d time.Duration) error { waited = append(waited, d); return nil }
			run, err := client.Run(context.Background(), 5)
			if err != nil || run.ID != 5 || calls != 2 || len(waited) != 1 || waited[0] != c.want {
				t.Errorf("run %+v, %v after %d calls and waits %v; want run 5 after one wait of %v", run, err, calls, waited, c.want)
			}
		})
	}
}

func TestAServerFaultIsTriedThreeTimes(t *testing.T) {
	t.Parallel()
	for _, faults := range []int{2, 3} {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if calls <= faults {
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"id": 5})
		}))
		client := NewClient(server.URL, "o/r", "")
		client.sleep = func(context.Context, time.Duration) error { return nil }
		_, err := client.Run(context.Background(), 5)
		server.Close()
		if faults == 2 && (err != nil || calls != 3) || faults == 3 && (err == nil || calls != 3) {
			t.Errorf("%d faults: %v after %d calls; want the third try to decide", faults, err, calls)
		}
	}
}

func TestEachHoursLowestRemainingIsKeptAndABudgetUnderAFifthIsWarned(t *testing.T) {
	t.Parallel()
	remaining := []string{"9000", "2500", "4000"}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", remaining[calls])
		w.Header().Set("X-RateLimit-Resource", "core")
		calls++
		json.NewEncoder(w).Encode(map[string]any{"id": 5})
	}))
	t.Cleanup(server.Close)
	client := NewClient(server.URL, "o/r", "")
	hour := time.Date(2026, 12, 18, 20, 10, 0, 0, time.UTC)
	client.now = func() time.Time { return hour }
	for range remaining {
		if _, err := client.Run(context.Background(), 5); err != nil {
			t.Fatal(err)
		}
	}
	readings := client.Readings()
	if len(readings) != 1 || readings[0].Hour != hour.Truncate(time.Hour) || readings[0].Limit != 15000 || readings[0].Lowest != 2500 || readings[0].Calls != 3 || !readings[0].Low() {
		t.Errorf("readings %+v, want one hour whose lowest remaining is 2,500 of 15,000, under a fifth", readings)
	}
}
