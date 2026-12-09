package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// archiveServer serves GitHub's archive path of each commit as a body of its own, failing the
// first `fail` requests with 503, and counts the requests of each path.
type archiveServer struct {
	mu    sync.Mutex
	hits  map[string]int
	fail  int
	bodyf func(commit string) string
}

func (s *archiveServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.hits[r.URL.Path]++
	failing := s.fail > 0
	if failing {
		s.fail--
	}
	s.mu.Unlock()
	commit, ok := strings.CutPrefix(r.URL.Path, "/cybermonklabs/legion/archive/")
	commit, ok2 := strings.CutSuffix(commit, ".tar.gz")
	switch {
	case !ok || !ok2:
		http.NotFound(w, r)
	case failing:
		http.Error(w, "busy", http.StatusServiceUnavailable)
	default:
		_, _ = w.Write([]byte(s.bodyf(commit)))
	}
}

func digestOf(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// TestPlanWritesTheDispatchedCommitAndItsDigest: a dispatch that names two-builds-previous, by tag
// or by commit, gets that commit and the SHA-256 of GitHub's archive of it in the shard plan, from
// one download; a commit outside the checked-out commit's history, one older than
// legion-envoy-v30.11.0, a name that is no commit, a checkout without the floor's tag and an
// archive the server does not give are each refused, and the plan is not written.
func TestPlanWritesTheDispatchedCommitAndItsDigest(t *testing.T) {
	root, commits := gitRepo(t, "older", "floor", "previous", "head")
	older, floor, previous := commits[0], commits[1], commits[2]
	git(t, root, "tag", "legion-envoy-v30.11.0", floor)
	git(t, root, "tag", "-a", "-m", "release", "legion-envoy-v30.12.0", previous)
	git(t, root, "checkout", "-q", "-b", "side", floor)
	git(t, root, "commit", "-q", "--allow-empty", "-m", "side")
	side := git(t, root, "rev-parse", "HEAD")
	git(t, root, "checkout", "-q", "main")
	configs, cold, answers := sampleConfigurations(t, root)

	server := &archiveServer{hits: map[string]int{}, bodyf: func(commit string) string { return "the archive of " + commit + "\n" }}
	ts := httptest.NewServer(server)
	defer ts.Close()
	d := func() deps {
		return deps{
			query:      (&fakeQuery{answers: answers}).query,
			archiveURL: func(commit string) string { return ts.URL + "/cybermonklabs/legion/archive/" + commit + ".tar.gz" },
			retryWait:  1,
		}
	}
	plan := func(t *testing.T, named string) (int, string, *shardPlan) {
		t.Helper()
		out := filepath.Join(t.TempDir(), "shard-plan.json")
		var stdout, stderr bytes.Buffer
		status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "2", "--shards-arm64", "2", "--base", "HEAD^", "--registry-mode", "head", "--two-builds-previous", named, "--out", out}, &stdout, &stderr, d())
		if status != 0 {
			return status, stderr.String(), nil
		}
		p, err := readPlan(out)
		if err != nil {
			t.Fatal(err)
		}
		return status, stderr.String(), p
	}

	for _, named := range []string{"legion-envoy-v30.12.0", previous, previous[:10]} {
		t.Run("names "+named, func(t *testing.T) {
			path := "/cybermonklabs/legion/archive/" + previous + ".tar.gz"
			before := server.hits[path]
			status, stderr, p := plan(t, named)
			if status != 0 {
				t.Fatalf("exit %d: %s", status, stderr)
			}
			want := previousBuild{Named: named, Commit: previous, SHA256: digestOf("the archive of " + previous + "\n")}
			if p.TwoBuildsPrevious == nil || *p.TwoBuildsPrevious != want {
				t.Errorf("the plan's previous build is %+v, want %+v", p.TwoBuildsPrevious, want)
			}
			if got := server.hits[path] - before; got != 1 {
				t.Errorf("the archive was downloaded %d times, want once", got)
			}
			if !strings.Contains(stderr, "legion-envoy-v30.12.0") {
				t.Errorf("the log does not name the release tag at the commit: %s", stderr)
			}
		})
	}

	t.Run("a server that fails twice and then answers", func(t *testing.T) {
		server.fail = 2
		status, stderr, p := plan(t, previous)
		if status != 0 || p.TwoBuildsPrevious == nil || p.TwoBuildsPrevious.SHA256 != digestOf("the archive of "+previous+"\n") {
			t.Fatalf("exit %d, previous %+v: %s", status, p, stderr)
		}
	})

	for _, c := range []struct {
		name, named, why string
	}{
		{"a commit outside the history", side, "which is not in the history of " + commits[3]},
		{"a commit older than the floor", older, "which is older than legion-envoy-v30.11.0"},
		{"a name that is no commit", "no-such-ref", "which is no commit of this repository's main history or release tags"},
	} {
		t.Run(c.name, func(t *testing.T) {
			hits := len(server.hits)
			status, stderr, _ := plan(t, c.named)
			if status != 1 || !strings.Contains(stderr, c.why) {
				t.Errorf("exit %d, stderr %q; want 1 and %q", status, stderr, c.why)
			}
			if len(server.hits) != hits {
				t.Errorf("a refused commit was downloaded")
			}
		})
	}

	t.Run("an archive the server does not give", func(t *testing.T) {
		ts404 := httptest.NewServer(http.NotFoundHandler())
		defer ts404.Close()
		out := filepath.Join(t.TempDir(), "shard-plan.json")
		var stdout, stderr bytes.Buffer
		dd := d()
		dd.archiveURL = func(commit string) string { return ts404.URL + "/" + commit + ".tar.gz" }
		if status := runWith([]string{"plan", "--root", root, "--configurations", configs, "--workflow", writeWorkflow(t), "--cold-seconds", cold, "--shards-x64", "2", "--shards-arm64", "2", "--base", "HEAD^", "--registry-mode", "head", "--two-builds-previous", previous, "--out", out}, &stdout, &stderr, dd); status != 1 || !strings.Contains(stderr.String(), "404") {
			t.Errorf("exit %d, stderr %q; want 1 naming the 404", status, stderr.String())
		}
	})

	t.Run("a checkout without the floor's tag", func(t *testing.T) {
		git(t, root, "tag", "-d", "legion-envoy-v30.11.0")
		defer git(t, root, "tag", "legion-envoy-v30.11.0", floor)
		status, stderr, _ := plan(t, previous)
		if status != 1 || !strings.Contains(stderr, "holds no legion-envoy-v30.11.0") {
			t.Errorf("exit %d, stderr %q; want 1 naming the missing floor", status, stderr)
		}
	})
}
