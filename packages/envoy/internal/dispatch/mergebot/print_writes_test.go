package mergebot_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/mergebottest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// recordingGitHub is a GitHub that answers every read the bot's print path makes of botRepo, the
// App's installation and its token mint, and takes every write it is sent, recording each request.
// A write is any request but a GET or a HEAD, the App's token mint, and a GraphQL request that is
// no mutation: an enqueue or a dequeue is a GraphQL mutation, and a check run a POST. The App's
// installation grants writes, so a write the path made would reach the fake, not be refused.
type recordingGitHub struct {
	t      *testing.T
	base   string
	mu     sync.Mutex
	reads  []string
	writes []string
	// The fixture GitHub answers: each pull request, the runs of each merge group, the jobs and
	// the failed-target files of each run, and each pull request's files.
	pulls    map[int]map[string]any
	runs     map[string][]map[string]any
	jobs     map[int64][]map[string]any
	targets  map[int64][]byte
	files    map[int][]map[string]any
	removals map[int][]map[string]any
}

// granted is every permission the fake's installation holds, writes among them.
var granted = map[string]string{"actions": "write", "checks": "write", "contents": "write", "metadata": "read", "pull_requests": "write", "statuses": "read", "issues": "write"}

// ownTransport is the App client option of each test's client: a transport of the test's own. On
// http.DefaultTransport, another parallel test's server Close (httptest.Server.Close) closes the
// connection a bodiless answer, such as an artifact's redirect, has just put back in the idle pool,
// and the request fails with "CloseIdleConnections called"
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md).
func ownTransport(t *testing.T) githubapp.Option {
	t.Helper()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	return githubapp.WithHTTPClient(&http.Client{Transport: transport})
}

func newRecordingGitHub(t *testing.T) (*recordingGitHub, *githubapp.Client) {
	t.Helper()
	g := &recordingGitHub{t: t, pulls: map[int]map[string]any{}, runs: map[string][]map[string]any{},
		jobs: map[int64][]map[string]any{}, targets: map[int64][]byte{}, files: map[int][]map[string]any{}, removals: map[int][]map[string]any{}}
	g.base = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.mergebot", PEM: pemText}, g.base, ownTransport(t))
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	return g, client
}

// pull makes #number at its test head a pull request of the fake, merged where mergedAt is not
// zero, with its change's files.
func (g *recordingGitHub) pull(number int, mergedAt time.Time, files ...string) {
	pr := map[string]any{"number": number, "state": "open", "merged": false, "merged_at": nil, "changed_files": len(files),
		"user": map[string]any{"login": "alice"}, "created_at": botPassAt.Add(-24 * time.Hour).Format(time.RFC3339),
		"head": map[string]any{"sha": botHead(number), "ref": fmt.Sprintf("branch-%d", number), "repo": map[string]any{"full_name": botRepo}},
		"base": map[string]any{"ref": botBranch, "repo": map[string]any{"archived": false}}}
	if !mergedAt.IsZero() {
		pr["state"], pr["merged"], pr["merged_at"] = "closed", true, mergedAt.Format(time.RFC3339)
	}
	g.pulls[number] = pr
	for _, f := range files {
		g.files[number] = append(g.files[number], map[string]any{"filename": f, "status": "modified"})
	}
}

func (g *recordingGitHub) failedCheckRemoval(number int, group string) {
	g.removals[number] = append(g.removals[number], map[string]any{
		"__typename": "RemovedFromMergeQueueEvent", "id": fmt.Sprintf("removal-%d-%s", number, group),
		"reason": "failed_checks", "createdAt": botPassAt.Add(-21 * time.Minute).Format(time.RFC3339),
		"beforeCommit": map[string]any{"oid": group},
	})
}

// run makes run id, of the merge group at sha, completed with conclusion, its failed jobs failed,
// the k-th of them with the job and check run id id*100+k, each completed with the step that runs
// its configuration groups (mergebot.FailedTargetsStep) its one failed step. targets[id], where
// set, is the file the first of them uploaded, named for its id.
func (g *recordingGitHub) run(sha string, id int64, conclusion string, failedJobs ...string) {
	g.runs[sha] = append(g.runs[sha], map[string]any{"id": id, "run_attempt": 1, "head_sha": sha, "status": "completed", "conclusion": conclusion,
		"event": "merge_group", "path": ".github/workflows/ci.yaml", "created_at": botPassAt.Add(-time.Hour).Format(time.RFC3339),
		"updated_at": botPassAt.Add(-22 * time.Minute).Format(time.RFC3339), "repository": map[string]any{"full_name": botRepo}})
	for k, name := range failedJobs {
		steps := []map[string]any{
			{"name": "Set up job", "status": "completed", "conclusion": "success", "number": 1},
			{"name": mergebot.FailedTargetsStep, "status": "completed", "conclusion": "failure", "number": 2},
		}
		g.jobs[id] = append(g.jobs[id], map[string]any{"id": id*100 + int64(k), "check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", botRepo, id*100+int64(k)),
			"name": name, "head_sha": sha, "status": "completed", "conclusion": "failure", "steps": steps})
	}
}

// requests is what the fake was sent: every read and every write, each as `METHOD path`.
func (g *recordingGitHub) requests() (reads, writes []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.reads), slices.Clone(g.writes)
}

func (g *recordingGitHub) encode(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		g.t.Errorf("encode the fake GitHub's answer: %v", err)
	}
}

func (g *recordingGitHub) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	path, repo := r.URL.Path, "/repos/"+botRepo
	request := r.Method + " " + path
	write := true
	switch {
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		write = false
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		write = false
	case r.Method == http.MethodPost && path == "/graphql":
		var q struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(body, &q)
		write = strings.HasPrefix(strings.TrimSpace(q.Query), "mutation")
		request += " " + strings.TrimSpace(q.Query)
	}
	g.mu.Lock()
	if write {
		g.writes = append(g.writes, request)
	} else {
		g.reads = append(g.reads, request)
	}
	g.mu.Unlock()
	if write {
		// The fake takes the write, as a GitHub that granted it would.
		g.encode(w, http.StatusCreated, map[string]any{"id": 1, "data": map[string]any{}})
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch tail, ours := strings.CutPrefix(path, repo); {
	case path == "/graphql":
		var asked struct {
			Variables struct {
				Number int `json:"number"`
			} `json:"variables"`
		}
		if err := json.Unmarshal(body, &asked); err != nil {
			g.t.Errorf("decode removal query: %v", err)
		}
		g.encode(w, http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"timelineItems": map[string]any{"nodes": append([]map[string]any{}, g.removals[asked.Variables.Number]...),
				"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}},
		}}}})
	case path == repo:
		// A scoped token's mint reads the repository's id first.
		g.encode(w, http.StatusOK, map[string]any{"id": 1, "full_name": botRepo})
	case path == repo+"/installation":
		g.encode(w, http.StatusOK, map[string]any{"id": 1, "app_slug": "merge-bot-test", "permissions": granted})
	case path == "/app/installations/1" && r.Method == http.MethodGet:
		g.encode(w, http.StatusOK, map[string]any{"id": 1, "permissions": granted})
	case strings.HasSuffix(path, "/access_tokens"):
		var asked struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		_ = json.Unmarshal(body, &asked)
		minted := map[string]any{"token": "ghs_merge_bot_read", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": asked.Permissions}
		if len(asked.RepositoryIDs) > 0 {
			// A token scoped to the repository, as a write's mint asks for one.
			minted["token"], minted["repository_selection"] = "ghs_merge_bot_scoped", "selected"
			minted["repositories"] = []map[string]any{{"id": 1, "full_name": botRepo}}
		}
		g.encode(w, http.StatusCreated, minted)
	case ours && strings.HasPrefix(tail, "/pulls/") && strings.HasSuffix(tail, "/files"):
		number, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(tail, "/pulls/"), "/files"))
		files := []map[string]any{}
		if r.URL.Query().Get("page") == "1" {
			files = append(files, g.files[number]...)
		}
		g.encode(w, http.StatusOK, files)
	case ours && strings.HasPrefix(tail, "/pulls/"):
		number, _ := strconv.Atoi(strings.TrimPrefix(tail, "/pulls/"))
		if pr, held := g.pulls[number]; held {
			g.encode(w, http.StatusOK, pr)
			return
		}
		githubtest.Unexpected(g.t, w, r)
	case ours && tail == "/actions/workflows/ci.yaml/runs":
		runs := g.runs[r.URL.Query().Get("head_sha")]
		page := runs
		if r.URL.Query().Get("page") != "1" || r.URL.Query().Get("event") != "merge_group" {
			page = nil
		}
		g.encode(w, http.StatusOK, map[string]any{"total_count": len(runs), "workflow_runs": append([]map[string]any{}, page...)})
	case ours && strings.HasPrefix(tail, "/actions/runs/") && strings.Contains(tail, "/attempts/") && strings.HasSuffix(tail, "/jobs"):
		id, _ := strconv.ParseInt(strings.Split(tail, "/")[3], 10, 64)
		jobs := g.jobs[id]
		page := jobs
		if r.URL.Query().Get("page") != "1" {
			page = nil
		}
		g.encode(w, http.StatusOK, map[string]any{"total_count": len(jobs), "jobs": append([]map[string]any{}, page...)})
	case ours && strings.HasPrefix(tail, "/actions/runs/") && strings.HasSuffix(tail, "/artifacts"):
		id, _ := strconv.ParseInt(strings.Split(tail, "/")[3], 10, 64)
		artifacts := []map[string]any{}
		if zipped, held := g.targets[id]; held && r.URL.Query().Get("page") == "1" {
			sum := sha256.Sum256(zipped)
			// The failed-target file of the run's first failed job, named for its check run id.
			artifacts = append(artifacts, map[string]any{"id": id, "name": fmt.Sprintf("%s%d", mergebot.FailedTargetsArtifactPrefix, id*100),
				"size_in_bytes": len(zipped), "digest": "sha256:" + hex.EncodeToString(sum[:]), "expired": false, "workflow_run": map[string]any{"id": id}})
		}
		total := 0
		if _, held := g.targets[id]; held {
			total = 1
		}
		g.encode(w, http.StatusOK, map[string]any{"total_count": total, "artifacts": artifacts})
	case ours && strings.HasPrefix(tail, "/actions/artifacts/") && strings.HasSuffix(tail, "/zip"):
		id := strings.TrimSuffix(strings.TrimPrefix(tail, "/actions/artifacts/"), "/zip")
		w.Header().Set("Location", g.base+"/storage/"+id)
		w.WriteHeader(http.StatusFound)
	case strings.HasPrefix(path, "/storage/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/storage/"), 10, 64)
		w.Header().Set("Content-Type", "application/zip")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(g.targets[id])
	case path == "/app":
		g.encode(w, http.StatusOK, map[string]any{"id": 42, "slug": "merge-bot-tests"})
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

// zipOf is a zip holding one file, name, with data: an artifact as upload-artifact makes it.
func zipOf(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	file, err := archive.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// Print mode records groups and outcomes without a GitHub write. The path built by cmd/dispatch
// reads through the App adapter against a GitHub that records requests and accepts writes.
// Cases cover a recorded group, a head removed from the queue, and observed merge-group runs.
// Each requires the expected reads and records, so a path that stops early cannot pass merely
// because it wrote nothing.
func TestMergeBotPrintWritesNothing(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name string
		// set up GitHub and the queue reads, and answers the evaluation the pass hands the bot.
		setup func(t *testing.T, g *recordingGitHub, pool func(at time.Duration, groups ...mergebot.QueueGroup)) (mergewindow.Snapshot, mergewindow.Evaluation)
		// reads are reads the case must have made, each `METHOD path`.
		reads []string
		// reached is the record the case must find.
		reached func(t *testing.T, s *mergebotstore.Store)
	}{{
		name: "the group a pass records",
		setup: func(t *testing.T, g *recordingGitHub, _ func(time.Duration, ...mergebot.QueueGroup)) (mergewindow.Snapshot, mergewindow.Evaluation) {
			in := botInput([]mergewindow.PullRequest{readyPull(4, 1)}, 4)
			return in.Snapshot, in.Evaluation
		},
		reached: func(t *testing.T, s *mergebotstore.Store) {
			last, held, err := s.LastGroup(t.Context(), botRepo)
			if err != nil || !held || !slices.Equal(botMembers(last), []int{4}) {
				t.Fatalf("the last group recorded is %+v (%t, %v); want #4's", last, held, err)
			}
		},
	}, {
		name: "a head that leaves the queue on its own failure",
		setup: func(t *testing.T, g *recordingGitHub, queue func(time.Duration, ...mergebot.QueueGroup)) (mergewindow.Snapshot, mergewindow.Evaluation) {
			queue(-30*time.Minute, group("g2", 1, 2, 3))
			queue(-20 * time.Minute)
			g.pull(2, time.Time{}, "b/b.go")
			g.pull(3, time.Time{}, "a/a.go")
			g.run("g2", 21, "failure", "go (leg 1)", mergebot.CIOKCheck)
			g.failedCheckRemoval(2, "g2")
			g.failedCheckRemoval(3, "g2")
			g.targets[21] = zipOf(t, mergebot.FailedTargetsName, failedTargets(t, true, aTest))
			return mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA}, mergewindow.Evaluation{}
		},
		reads: []string{"GET /repos/" + botRepo + "/actions/runs/21/artifacts", "GET /repos/" + botRepo + "/pulls/3/files"},
		reached: func(t *testing.T, s *mergebotstore.Store) {
			want := []string{
				outcomeText(mergebot.Outcome{Number: 2, Kind: mergebot.OutcomeLeftOther, At: botPassAt.Add(-22 * time.Minute), GroupSHA: "g2", Run: 21}),
				outcomeText(mergebot.Outcome{Number: 3, Kind: mergebot.OutcomeLeftOwnFailure, At: botPassAt.Add(-22 * time.Minute), GroupSHA: "g2", Run: 21, Test: "//a:a_test"}),
			}
			if got := recordedOutcomes(t, s); !slices.Equal(got, want) {
				t.Fatalf("the bot recorded\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
			}
		},
	}, {
		name: "the merge groups a queue read holds",
		setup: func(t *testing.T, g *recordingGitHub, queue func(time.Duration, ...mergebot.QueueGroup)) (mergewindow.Snapshot, mergewindow.Evaluation) {
			queue(-30*time.Minute, group("g1", 1, 1), group("g5", 2, 5))
			queue(-20*time.Minute, group("g5", 1, 5))
			g.pull(1, botPassAt.Add(-25*time.Minute), "c.go")
			g.run("g1", 11, "success")
			return mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA}, mergewindow.Evaluation{}
		},
		reads: []string{"GET /repos/" + botRepo + "/pulls/1", "GET /repos/" + botRepo + "/actions/workflows/ci.yaml/runs"},
		reached: func(t *testing.T, s *mergebotstore.Store) {
			want := []string{outcomeText(mergebot.Outcome{Number: 1, Kind: mergebot.OutcomeLanded, At: botPassAt.Add(-25 * time.Minute), GroupSHA: "g1"})}
			if got := recordedOutcomes(t, s); !slices.Equal(got, want) {
				t.Fatalf("the bot recorded\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
			}
		},
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			s := mergebotstore.New(pool)
			g, client := newRecordingGitHub(t)
			queue := func(at time.Duration, groups ...mergebot.QueueGroup) {
				queueRead(t, pool, botRepo, botPassAt.Add(at), groups...)
			}
			snapshot, evaluation := row.setup(t, g, queue)
			evaluation.PassAt = botPassAt
			paths := &modeWritePaths{}
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: mergebotgithub.New(client),
				Now:     func() time.Time { return botPassAt },
				Builder: paths, Tokens: paths, Writes: paths,
				Results: func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true}, nil
				}}

			deliverEvaluation(t, pool, bot, botRepo, snapshot, evaluation)
			bot.Step(t.Context())
			if writes, tokens := paths.snapshot(); len(writes) != 0 || tokens != 0 {
				t.Fatalf("print wrote through a staging or land path: %v, token mints=%d", writes, tokens)
			}

			reads, writes := g.requests()
			if len(writes) != 0 {
				t.Fatalf("the print path wrote to GitHub:\n  %s", strings.Join(writes, "\n  "))
			}
			for _, want := range row.reads {
				if !slices.ContainsFunc(reads, func(read string) bool { return read == want }) {
					t.Fatalf("the print path made no read %q, so its silence proves nothing; it read\n  %s", want, strings.Join(reads, "\n  "))
				}
			}
			row.reached(t, s)
		})
	}
	// cmd/dispatch builds a print bot with every surface land uses: the staging store, the landing's
	// reads and writes, and the window lease. Each case below gives such a bot a passed staging that
	// land would merge now, runs the print path (Step) on it, and requires that print wrote nothing
	// of the kind the case names. Its control then moves the same bot to land, which writes that, so
	// print's silence is not that of a state where no path would write.
	for _, row := range []struct {
		name string
		// wrote is each write of the case's kind that the bot has made.
		wrote func(t *testing.T, r *stagingRig, g *landingGitHub) []string
	}{{
		name:  "a merge it journals of a staging land would merge",
		wrote: func(t *testing.T, r *stagingRig, _ *landingGitHub) []string { return journal(t, r) },
	}, {
		name:  "a merge it does not journal of a staging land would merge",
		wrote: func(_ *testing.T, _ *stagingRig, g *landingGitHub) []string { return g.merges() },
	}, {
		name: "a merge-bot success on a head land would merge",
		wrote: func(_ *testing.T, _ *stagingRig, g *landingGitHub) []string {
			return slices.DeleteFunc(g.posts(), func(p string) bool { return !strings.HasSuffix(p, " success") })
		},
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 4}
			r.b.Modes[stagingRepo] = mergebot.ModePrint
			printStep(t, r)
			if got := row.wrote(t, r, g); len(got) != 0 {
				t.Fatalf("the print path wrote %v", got)
			}
			if writes := slices.Concat(g.merges(), g.posts()); len(writes) != 0 {
				t.Fatalf("the print path wrote to GitHub: %v", writes)
			}
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.step(t)
			if got := row.wrote(t, r, g); len(got) == 0 {
				t.Fatalf("control: land wrote nothing of this kind for the staging, so print's silence proves nothing: calls=%v", g.calls)
			}
		})
	}
}

// printStep runs one step of r's bot as cmd/dispatch runs it (Step), after a window pass that
// judged the rig's snapshot anew, and requires that the print path ran: it recorded print's group.
func printStep(t *testing.T, r *stagingRig) {
	t.Helper()
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	evaluation := r.readiness.Evaluation
	evaluation.Judgement, evaluation.PassAt = mergebottest.Judgement(t, r.p, now), now
	// The rig's staging step took the repository's staging claim (its half cursor) moments ago. With
	// a staging interval of a microsecond the claim is free at this step, as it is one interval later
	// in a deployment, so a write print made behind the claim would run.
	r.b.Intervals.Staging = time.Microsecond
	r.b.OnEvaluation(t.Context(), stagingRepo, r.readiness.Snapshot, evaluation)
	r.b.Step(t.Context())
	if last, held, err := r.s.LastGroup(t.Context(), stagingRepo); err != nil || !held || last.Mode != mergebot.ModePrint {
		t.Fatalf("the print path did not run: last group %+v (%t, %v); logs=%s", last, held, err, r.logs.String())
	}
}
