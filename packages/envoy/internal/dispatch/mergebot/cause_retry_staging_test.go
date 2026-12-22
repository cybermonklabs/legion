package mergebot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func stagingFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func retryRig(t *testing.T) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	r.g.jobs[100] = redStagingJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	r.g.jobs[200] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	return r
}

func recordedRetryPair() mergebot.RetryPair {
	return mergebot.RetryPair{Target: "//pkg:x_test", Key: strings.Repeat("a", 64), Members: []int{2}}
}

// The bot can finish a retry already written by an older executable, but cannot create a new one.
func seedRecordedRetry(t *testing.T, r *stagingRig, pairs ...mergebot.RetryPair) {
	t.Helper()
	if len(pairs) == 0 {
		pairs = []mergebot.RetryPair{recordedRetryPair()}
	}
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || s.Verdict != "" {
		t.Fatalf("could not prepare the original push: %+v", s)
	}
	push := mergebot.StagingPush{N: 2, Ref: fmt.Sprintf("automation/merge-bot/%s/2", s.ID), Reason: mergebot.PushRetry, Retry: pairs}
	if added, err := r.s.IntendPush(t.Context(), stagingRepo, s.ID, 1, 100, push); err != nil || !added {
		t.Fatalf("seed an earlier build's retry: %t, %v", added, err)
	}
	r.step(t)
	if s := r.first(t); len(s.Pushes) != 2 || s.Verdict != "" {
		t.Fatalf("recorded retry did not remain live: %+v; %s", s, r.logs.String())
	}
}

func requireNoRetry(t *testing.T, r *stagingRig, want mergebot.StagingVerdict) {
	t.Helper()
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Verdict != want {
		t.Fatalf("unexpected retry or verdict: %+v; logs %s", s, r.logs.String())
	}
}

func TestMergeBotDoesNotStartAKeyedRetryFromAFailedTest(t *testing.T) {
	t.Parallel()
	requireNoRetry(t, retryRig(t), mergebot.StagingLeaves)
}

func retryPass(t *testing.T, key string, cached bool, want mergebot.StagingVerdict) {
	t.Helper()
	r := retryRig(t)
	seedRecordedRetry(t, r)
	r.g.jobs[200] = greenStagingJobs()
	var fixture struct {
		Targets []struct {
			Label, Status string
			Spawns        []struct {
				Key      string
				CacheHit bool `json:"cache_hit"`
			}
		}
	}
	if err := json.Unmarshal(stagingFile(t, "staging-executed-targets.json"), &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Targets) != 1 || len(fixture.Targets[0].Spawns) != 1 {
		t.Fatal("execution fixture must name one target and spawn")
	}
	target, spawn := fixture.Targets[0], fixture.Targets[0].Spawns[0]
	if key != strings.Repeat("a", 64) {
		spawn.Key = key
	}
	r.g.executed[200] = []mergebot.ExecutedTarget{{Label: target.Label, Status: target.Status, Spawns: []mergebot.ExecutedSpawn{{Key: spawn.Key, CacheHit: cached || spawn.CacheHit}}}}
	r.step(t)
	if s := r.first(t); s.Verdict != want {
		t.Fatalf("retry verdict %+v", s)
	}
}

func TestMergeBotRedGroupAdmitsARetryPassAtTheSameKey(t *testing.T) {
	t.Parallel()
	retryPass(t, strings.Repeat("a", 64), false, mergebot.StagingPassed)
}

func TestMergeBotRedGroupARetryPassAtAnotherKeyIsNotAdmitted(t *testing.T) {
	t.Parallel()
	retryPass(t, strings.Repeat("b", 64), false, mergebot.StagingLeaves)
}

func TestMergeBotRedGroupARetryPassServedFromTheCacheIsNotAdmitted(t *testing.T) {
	t.Parallel()
	retryPass(t, strings.Repeat("a", 64), true, mergebot.StagingLeaves)
}

func TestMergeBotRedGroupTheFailureStartIsAttemptOnesOnGitHub(t *testing.T) {
	t.Parallel()
	r := retryRig(t)
	start := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		permissions := map[string]string{"actions": "read", "checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
		switch req.URL.Path {
		case "/repos/" + stagingRepo + "/installation", "/app/installations/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "permissions": permissions})
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_staging", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "permissions": permissions})
		case "/repos/" + stagingRepo + "/actions/runs/100/attempts/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 100, "run_attempt": 1, "created_at": start.Format(time.RFC3339), "run_started_at": start.Format(time.RFC3339)})
		case "/repos/" + stagingRepo + "/actions/runs/100":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 100, "run_attempt": 2, "created_at": start.Format(time.RFC3339), "run_started_at": start.Add(2 * time.Hour).Format(time.RFC3339)})
		default:
			t.Errorf("unexpected attempt read %s", req.URL)
			http.NotFound(w, req)
		}
	}})
	_, pem := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.staging-attempt", PEM: pem}, base, ownTransport(t))
	if err != nil {
		t.Fatal(err)
	}
	r.b.StagingGitHub = attemptReadingStaging{stagingReads: r.g, attempt: mergebotgithub.New(client)}
	requireNoRetry(t, r, mergebot.StagingLeaves)
	if s := r.first(t); s.FirstFailure.Attempt != 1 || !s.FirstFailure.StartedAt.Equal(start) {
		t.Fatalf("lost attempt-one start %+v", s.FirstFailure)
	}
}

type attemptReadingStaging struct {
	*stagingReads
	attempt mergebot.StagingReads
}

func (g attemptReadingStaging) AttemptStarted(ctx context.Context, repo string, run int64, attempt int) (time.Time, error) {
	return g.attempt.AttemptStarted(ctx, repo, run, attempt)
}

func TestMergeBotRetryRequiresEveryTargetAndKey(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"targets", "keys"} {
		for _, missing := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("%s/missing_%d", shape, missing), func(t *testing.T) {
				r := retryRig(t)
				pairs := []mergebot.RetryPair{recordedRetryPair(), {Target: "//other:y_test", Key: strings.Repeat("b", 64), Members: []int{1}}}
				if shape == "keys" {
					pairs[1].Target, pairs[1].Members = pairs[0].Target, []int{2}
				}
				seedRecordedRetry(t, r, pairs...)
				r.g.jobs[200] = greenStagingJobs()
				for i, pair := range pairs {
					if i != missing {
						r.g.executed[200] = append(r.g.executed[200], mergebot.ExecutedTarget{
							Label: pair.Target, Status: "PASSED", Spawns: []mergebot.ExecutedSpawn{{Key: pair.Key}},
						})
					}
				}
				r.step(t)
				st := r.first(t)
				left := recoveryLeft(t, r)
				if missing < 0 {
					if st.Verdict != mergebot.StagingPassed || len(left) != 0 {
						t.Fatalf("two proved pairs did not pass: %+v %+v", st, left)
					}
				} else if st.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != pairs[missing].Members[0] || left[0].Test != pairs[missing].Target {
					t.Fatalf("an unproved pair lost its own failure attribution: %+v %+v", st, left)
				}
			})
		}
	}
}

func TestMergeBotRetryRejectsAPassedTargetWithoutSpawnEvidence(t *testing.T) {
	t.Parallel()
	r := retryRig(t)
	seedRecordedRetry(t, r)
	r.g.jobs[200] = greenStagingJobs()
	r.g.executed[200] = []mergebot.ExecutedTarget{{Label: "//pkg:x_test", Status: "PASSED"}}
	r.step(t)
	st := r.first(t)
	left := recoveryLeft(t, r)
	if st.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Test != "//pkg:x_test" {
		t.Fatalf("a passed label without spawn proof erased its original failure: %+v %+v", st, left)
	}
}
