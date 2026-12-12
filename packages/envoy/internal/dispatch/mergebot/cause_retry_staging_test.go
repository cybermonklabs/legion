package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type fixtureFlakyRecord struct {
	record mergebotgithub.MainRecord
	err    error
	calls  []mergebot.FailureContext
}

func (f *fixtureFlakyRecord) Confirmed(_ context.Context, repo, target, key string, run int64, at time.Time) (bool, error) {
	f.calls = append(f.calls, mergebot.FailureContext{Run: run, StartedAt: at})
	if f.err != nil {
		return false, f.err
	}
	return f.record.Confirmed(repo, target, key, run, at)
}
func stagingFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func retryRig(t *testing.T) (*stagingRig, *fixtureFlakyRecord) {
	t.Helper()
	r := newStagingRig(t)
	record, err := mergebotgithub.DecodeMainRecord(stagingFile(t, "main-record.json"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixtureFlakyRecord{record: record}
	r.b.Flaky = f
	r.g.jobs[100] = redStagingJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	r.g.jobs[200] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	return r, f
}
func requireRetry(t *testing.T, r *stagingRig) {
	t.Helper()
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushRetry || len(s.Pushes[1].Retry) != 1 || s.Pushes[1].Retry[0].Target != "//pkg:x_test" || s.Pushes[1].Retry[0].Key != strings.Repeat("a", 64) || len(s.Pushes[1].Retry[0].Members) != 1 || s.Pushes[1].Retry[0].Members[0] != 2 || s.Verdict != "" {
		t.Fatalf("retry not intended: %+v; logs %s", s, r.logs.String())
	}
	var n int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("retry removed a member %d %v", n, err)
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
func TestMergeBotRedGroupRetriesATestTheRecordShowsFlakyAtItsKey(t *testing.T) {
	t.Parallel()
	r, _ := retryRig(t)
	requireRetry(t, r)
}
func retryPass(t *testing.T, key string, cached bool, want mergebot.StagingVerdict) {
	t.Helper()
	r, _ := retryRig(t)
	requireRetry(t, r)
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
func TestMergeBotRedGroupAnEmptyCauseWithAnUnreadableRecordIsNotRetried(t *testing.T) {
	t.Parallel()
	r, f := retryRig(t)
	r.g.failures[100] = mergebot.RunFailures{}
	f.err = errors.New("unreadable record")
	requireNoRetry(t, r, mergebot.StagingSplits)
}
func TestMergeBotRedGroupAnIncompleteCauseIsNotRetried(t *testing.T) {
	t.Parallel()
	incompleteStagingCause(t)
}
func TestMergeBotRedGroupAnIncompleteCauseWithConfirmedKeysIsNotRetried(t *testing.T) {
	t.Parallel()
	incompleteStagingCause(t)
}
func incompleteStagingCause(t *testing.T) {
	t.Helper()
	r, _ := retryRig(t)
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets-incomplete.json"))}
	requireNoRetry(t, r, mergebot.StagingLeaves)
}
func TestMergeBotRedGroupAnUnknownCauseWithConfirmedKeysIsNotRetried(t *testing.T) {
	t.Parallel()
	r, _ := retryRig(t)
	var listing struct {
		Jobs []struct {
			Artifact *string `json:"artifact"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(stagingFile(t, "staging-failed-targets-unknown/jobs.json"), &listing); err != nil {
		t.Fatal(err)
	}
	var files [][]byte
	for _, job := range listing.Jobs {
		var data []byte
		if job.Artifact != nil {
			data = stagingFile(t, "staging-failed-targets-unknown/"+*job.Artifact)
		}
		files = append(files, data)
	}
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(files...)}
	requireNoRetry(t, r, mergebot.StagingSplits)
}
func TestMergeBotRedGroupDoesNotRetryATestTheRecordDoesNotShowFlaky(t *testing.T) {
	t.Parallel()
	r, f := retryRig(t)
	f.record.ConfirmedFlaky = []mergebotgithub.FlakyTarget{}
	requireNoRetry(t, r, mergebot.StagingLeaves)
}
func TestMergeBotRedGroupDoesNotRetryATestFlakyAtAnotherKey(t *testing.T) {
	t.Parallel()
	r, f := retryRig(t)
	f.record.ConfirmedFlaky[0].InputKey = strings.Repeat("b", 64)
	requireNoRetry(t, r, mergebot.StagingLeaves)
}
func TestMergeBotRedGroupAnUnreadableRecordRetriesNothing(t *testing.T) {
	t.Parallel()
	r, f := retryRig(t)
	f.err = errors.New("unreadable")
	requireNoRetry(t, r, mergebot.StagingLeaves)
}
func TestMergeBotRedGroupRetriesATargetOncePerStaging(t *testing.T) {
	t.Parallel()
	r, _ := retryRig(t)
	requireRetry(t, r)
	r.g.jobs[200] = redStagingJobs()
	r.g.failures[200] = r.g.failures[100]
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 2 || s.Verdict != mergebot.StagingLeaves {
		t.Fatalf("target retried twice %+v", s)
	}
}
func TestMergeBotRedGroupATargetWithNoKeyIsNotRetried(t *testing.T) {
	t.Parallel()
	r, _ := retryRig(t)
	var failed mergebot.FailedTargetsFile
	if err := json.Unmarshal(stagingFile(t, "staging-failed-targets.json"), &failed); err != nil {
		t.Fatal(err)
	}
	failed.Targets[0].FailedInputKeys = nil
	data, err := json.Marshal(failed)
	if err != nil {
		t.Fatal(err)
	}
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(data)}
	requireNoRetry(t, r, mergebot.StagingLeaves)
}
func TestMergeBotRedGroupAConfirmationLaterThanTheFailedStartIsNotAdmitted(t *testing.T) {
	t.Parallel()
	for _, equal := range []bool{false, true} {
		t.Run(map[bool]string{false: "later", true: "equal"}[equal], func(t *testing.T) {
			r, f := retryRig(t)
			at := f.record.ConfirmedFlaky[0].Confirmation.At
			if equal {
				r.g.started[100] = at
				requireRetry(t, r)
			} else {
				r.g.started[100] = at.Add(-time.Second)
				requireNoRetry(t, r, mergebot.StagingLeaves)
			}
		})
	}
}
func TestMergeBotRedGroupTheFailureStartIsAttemptOnesOnGitHub(t *testing.T) {
	t.Parallel()
	r, f := retryRig(t)
	start := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	f.record.ConfirmedFlaky[0].Confirmation.At = start.Add(time.Hour)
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
	_, pem := githubapptest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.staging-attempt", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	r.b.StagingGitHub = attemptReadingStaging{stagingReads: r.g, attempt: mergebotgithub.New(client)}
	requireNoRetry(t, r, mergebot.StagingLeaves)
	if s := r.first(t); s.FirstFailure.Attempt != 1 || !s.FirstFailure.StartedAt.Equal(start) {
		t.Fatalf("lost attempt-one start %+v", s.FirstFailure)
	}
}
func TestMergeBotRedGroupARunCannotConfirmItsOwnFailure(t *testing.T) {
	t.Parallel()
	r, f := retryRig(t)
	f.record.ConfirmedFlaky[0].ExcludedRuns = append(f.record.ConfirmedFlaky[0].ExcludedRuns, 100)
	requireNoRetry(t, r, mergebot.StagingLeaves)
}
func TestMergeBotRedGroupASecondRetryAsksAboutTheFirstFailure(t *testing.T) {
	t.Parallel()
	r, f := retryRig(t)
	requireRetry(t, r)
	r.g.jobs[200] = redStagingJobs()
	r.g.failures[200] = mergebot.RunFailures{Jobs: failureEntries([]byte(strings.ReplaceAll(string(stagingFile(t, "staging-failed-targets.json")), "//pkg:x_test", "//pkg:z_test")))}
	second := f.record.ConfirmedFlaky[0]
	second.Target = "//pkg:z_test"
	f.record.ConfirmedFlaky = append(f.record.ConfirmedFlaky, second)
	r.g.started[200] = r.g.started[100].Add(time.Hour)
	r.step(t)
	if len(f.calls) < 2 {
		t.Fatalf("second target never looked up: %+v", f.calls)
	}
	for _, failure := range f.calls {
		if failure.Run != 100 || !failure.StartedAt.Equal(time.Date(2026, 12, 9, 1, 0, 0, 0, time.UTC)) {
			t.Fatalf("lookup changed original failure %+v", failure)
		}
	}
}
func TestMergeBotRedGroupARecordOfAnotherVersionAdmitsNothing(t *testing.T) {
	t.Parallel()
	r, f := retryRig(t)
	f.record.Version = 2
	requireNoRetry(t, r, mergebot.StagingLeaves)
}

type attemptReadingStaging struct {
	*stagingReads
	attempt mergebot.StagingReads
}

func (g attemptReadingStaging) AttemptStarted(ctx context.Context, repo string, run int64, attempt int) (time.Time, error) {
	return g.attempt.AttemptStarted(ctx, repo, run, attempt)
}

func retryPairSetRig(t *testing.T, shape string) (*stagingRig, *fixtureFlakyRecord, []mergebot.RetryPair) {
	t.Helper()
	r, record := retryRig(t)
	pairs := []mergebot.RetryPair{
		{Target: "//pkg:x_test", Key: strings.Repeat("a", 64), Members: []int{2}},
		{Target: "//other:y_test", Key: strings.Repeat("b", 64), Members: []int{1}},
	}
	var failed mergebot.FailedTargetsFile
	if err := json.Unmarshal(stagingFile(t, "staging-failed-targets.json"), &failed); err != nil {
		t.Fatal(err)
	}
	if shape == "keys" {
		pairs[1].Target, pairs[1].Members = pairs[0].Target, []int{2}
		failed.Targets[0].FailedInputKeys = []string{pairs[0].Key, pairs[1].Key}
	} else {
		failed.Packages = append(failed.Packages, "other")
		failed.Targets = append(failed.Targets, mergebot.FailedTarget{
			Label: pairs[1].Target, Status: "FAILED",
			Inputs: []string{"other/BUILD.bazel", "other/1.go"}, FailedInputKeys: []string{pairs[1].Key},
		})
	}
	second := record.record.ConfirmedFlaky[0]
	second.Target, second.InputKey = pairs[1].Target, pairs[1].Key
	record.record.ConfirmedFlaky = append(record.record.ConfirmedFlaky, second)
	data, err := json.Marshal(failed)
	if err != nil {
		t.Fatal(err)
	}
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(data)}
	return r, record, pairs
}

func TestMergeBotRetryRequiresEveryTargetAndKey(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"targets", "keys"} {
		for _, missing := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("%s/missing_%d", shape, missing), func(t *testing.T) {
				r, _, pairs := retryPairSetRig(t, shape)
				r.step(t)
				if st := r.first(t); st.Verdict != "" || len(st.Pushes) != 2 || len(st.Pushes[1].Retry) != 2 {
					t.Fatalf("both outstanding pairs were not admitted: %+v", st)
				}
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

func TestMergeBotRetryRequiresEveryTargetToBeConfirmedInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, unconfirmedFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(unconfirmedFirst), func(t *testing.T) {
			r, record, _ := retryPairSetRig(t, "targets")
			record.record.ConfirmedFlaky = record.record.ConfirmedFlaky[:1]
			if unconfirmedFirst {
				var failed mergebot.FailedTargetsFile
				if err := json.Unmarshal(r.g.failures[100].Jobs[0].TargetsFile, &failed); err != nil {
					t.Fatal(err)
				}
				failed.Targets[0], failed.Targets[1] = failed.Targets[1], failed.Targets[0]
				data, err := json.Marshal(failed)
				if err != nil {
					t.Fatal(err)
				}
				r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(data)}
			}
			requireNoRetry(t, r, mergebot.StagingLeaves)
			if left := recoveryLeft(t, r); len(left) != 2 {
				t.Fatalf("a partly confirmed cause lost an independently named member: %+v", left)
			}
		})
	}
}

func TestMergeBotRetryRejectsAPassedTargetWithoutSpawnEvidence(t *testing.T) {
	t.Parallel()
	r, _ := retryRig(t)
	requireRetry(t, r)
	r.g.jobs[200] = greenStagingJobs()
	r.g.executed[200] = []mergebot.ExecutedTarget{{Label: "//pkg:x_test", Status: "PASSED"}}
	r.step(t)
	st := r.first(t)
	left := recoveryLeft(t, r)
	if st.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Test != "//pkg:x_test" {
		t.Fatalf("a passed label without spawn proof erased its original failure: %+v %+v", st, left)
	}
}
