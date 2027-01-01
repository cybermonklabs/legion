//go:build testhooks

package delivery_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const rerunCommit = "cccccccccccccccccccccccccccccccccccccccc"

// stagingsWithReruns is one GitHub-tested staging, as the store reads it. The checks of its first
// push failed, and the bot ran the failed jobs of two Actions runs once more at the staging commit
// (spec R5): run 41, whose rerun GitHub took and whose newer attempt's end the bot read, and run
// 42, whose newer attempt GitHub already held when the bot read the run again, so the bot read
// that attempt and did not ask. The bot has read no end of the second push's run. The times are an
// hour east of UTC, which the answer gives in UTC.
func stagingsWithReruns() []mergebot.Staging {
	at := time.Date(2027, 1, 1, 11, 0, 0, 0, time.FixedZone("UTC+1", 3600))
	return []mergebot.Staging{{
		ID: uuid.MustParse("019b5a00-0000-7000-8000-000000000001"), Group: uuid.MustParse("019b5a00-0000-7000-8000-0000000000a1"),
		BaseSHA: strings.Repeat("b", 40), SHA: rerunCommit, Tree: strings.Repeat("d", 40), StartedAt: at, Tester: mergebot.TesterGitHub,
		Pushes: []mergebot.StagingPush{
			{
				N: 1, Ref: "automation/merge-bot/019b5a00/1", Reason: mergebot.PushFirst, IntendedAt: at, SentAt: at.Add(time.Minute), Run: 41, Attempt: 1,
				Reruns: []mergebot.StagingRerun{
					{Run: 41, Attempt: 1, Commit: rerunCommit, IntendedAt: at.Add(20 * time.Minute), RequestedAt: at.Add(21 * time.Minute), RerunAttempt: 2, CompletedAt: at.Add(40 * time.Minute)},
					{Run: 42, Attempt: 1, Commit: rerunCommit, IntendedAt: at.Add(20 * time.Minute), RerunAttempt: 3, Advanced: true},
				},
			},
			{N: 2, Ref: "automation/merge-bot/019b5a00/2", Reason: mergebot.PushRunsAgain, IntendedAt: at.Add(time.Hour)},
		},
	}}
}

// stagingAnswer is the staging route's answer for stagings, with or without attempts=true.
func stagingAnswer(t *testing.T, stagings []mergebot.Staging, attempts bool) []byte {
	t.Helper()
	reads := &buildStagingReads{stagings: stagings}
	answer, err := delivery.MergeBotStagingDayForTest(t.Context(), nil, reads, model.Viewer{All: true}, "acme/widgets", stagings[0].StartedAt, false, attempts)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// answeredPushes is every push of an answer, each as the members it gives.
func answeredPushes(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	var answer struct {
		Stagings []struct {
			Pushes []map[string]any `json:"pushes"`
		} `json:"stagings"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	var pushes []map[string]any
	for _, staging := range answer.Stagings {
		pushes = append(pushes, staging.Pushes...)
	}
	if len(pushes) == 0 {
		t.Fatalf("the answer %s holds no push, so this test reads nothing", raw)
	}
	return pushes
}

// With attempts=true each push gives the attempt of its run whose end the bot read, 0 before it
// read one, and a push with reruns gives each of their Actions runs with both attempts. Run 42's
// entry names the attempt GitHub already held, which the bot read, and no request.
func TestMergeBotStagingGivesEachPushItsAttemptAndRerunsWithAttempts(t *testing.T) {
	t.Parallel()
	pushes := answeredPushes(t, stagingAnswer(t, stagingsWithReruns(), true))
	if len(pushes) != 2 {
		t.Fatalf("the answer gives %d pushes, want the staging's 2: %v", len(pushes), pushes)
	}
	failed, unread := pushes[0], pushes[1]
	if attempt, given := failed["attempt"]; !given || attempt != float64(1) {
		t.Errorf("the failed push gives attempt %v (given %t), want 1", attempt, given)
	}
	want := []any{
		map[string]any{
			"run": float64(41), "attempt": float64(1), "commit": rerunCommit, "intended_at": "2027-01-01T10:20:00Z",
			"requested_at": "2027-01-01T10:21:00Z", "rerun_attempt": float64(2), "advanced": false, "completed_at": "2027-01-01T10:40:00Z",
		},
		map[string]any{
			"run": float64(42), "attempt": float64(1), "commit": rerunCommit, "intended_at": "2027-01-01T10:20:00Z",
			"requested_at": nil, "rerun_attempt": float64(3), "advanced": true, "completed_at": nil,
		},
	}
	if !reflect.DeepEqual(failed["reruns"], want) {
		t.Errorf("the failed push gives reruns %#v, want %#v", failed["reruns"], want)
	}
	if attempt, given := unread["attempt"]; !given || attempt != float64(0) {
		t.Errorf("a push whose run end the bot has not read gives attempt %v (given %t), want 0", attempt, given)
	}
	if reruns, given := unread["reruns"]; given {
		t.Errorf("a push with no rerun gives reruns %v, want none", reruns)
	}
}

// Without attempts=true the answer is the one a Dispatch before the parameter gave: no push gives
// an attempt or reruns, and the bytes are those of the same stagings without them.
func TestMergeBotStagingWithoutAttemptsAnswersAsBefore(t *testing.T) {
	t.Parallel()
	stagings := stagingsWithReruns()
	plain := stagingAnswer(t, stagings, false)
	for i, push := range answeredPushes(t, plain) {
		for _, key := range []string{"attempt", "reruns"} {
			if value, given := push[key]; given {
				t.Errorf("push %d gives %s %v without attempts=true", i, key, value)
			}
		}
	}
	for i := range stagings {
		for j := range stagings[i].Pushes {
			stagings[i].Pushes[j].Attempt, stagings[i].Pushes[j].Reruns = 0, nil
		}
	}
	if before := stagingAnswer(t, stagings, false); !bytes.Equal(plain, before) {
		t.Errorf("without attempts=true the answer is\n%s\nwant the answer for the stagings without attempts and reruns\n%s", plain, before)
	}
}

// stagingPushBeforeAttempts is merge-bot-check's push shape, dispatchStagingPush, at 0509d5a3, the
// commit before attempts=true, with its retry and base run shapes. build is kept raw: a GitHub
// push gives none. That reader refuses a key its shape does not hold (closedObject), which
// DisallowUnknownFields stands for here.
type stagingPushBeforeAttempts struct {
	N          int                       `json:"n"`
	Ref        string                    `json:"ref"`
	Reason     string                    `json:"reason"`
	IntendedAt time.Time                 `json:"intended_at"`
	SentAt     *time.Time                `json:"sent_at"`
	Run        int64                     `json:"run"`
	RunURL     string                    `json:"run_url"`
	Retry      []retryPairBeforeAttempts `json:"retry"`
	BaseRuns   []baseRunBeforeAttempts   `json:"base_runs"`
	Build      json.RawMessage           `json:"build,omitempty"`
	Named      []string                  `json:"named,omitempty"`
	NamedOf    int                       `json:"named_of,omitempty"`
}

type retryPairBeforeAttempts struct {
	Target string `json:"target"`
	Key    string `json:"key"`
}

type baseRunBeforeAttempts struct {
	Run     int64 `json:"run"`
	Attempt int   `json:"attempt"`
}

// readWithThePushShapeBeforeAttempts decodes each push of an answer into the push shape before
// attempts=true, refusing a key the shape does not hold, and counts the pushes it read.
func readWithThePushShapeBeforeAttempts(raw []byte) (int, error) {
	var answer struct {
		Stagings []struct {
			Pushes []json.RawMessage `json:"pushes"`
		} `json:"stagings"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return 0, err
	}
	read := 0
	for _, staging := range answer.Stagings {
		for _, push := range staging.Pushes {
			decoder := json.NewDecoder(bytes.NewReader(push))
			decoder.DisallowUnknownFields()
			var shape stagingPushBeforeAttempts
			if err := decoder.Decode(&shape); err != nil {
				return read, err
			}
			read++
		}
	}
	return read, nil
}

// A deployed merge-bot-check built before attempts=true reads this server's answer to a read
// without the parameter. The control: the same reader refuses the answer to attempts=true, so the
// read without it could fail.
func TestTheStagingReaderBeforeAttemptsReadsTheAnswerWithoutTheParameter(t *testing.T) {
	t.Parallel()
	stagings := stagingsWithReruns()
	if read, err := readWithThePushShapeBeforeAttempts(stagingAnswer(t, stagings, false)); err != nil || read != 2 {
		t.Fatalf("the reader before attempts=true read %d of 2 pushes of the answer without it: %v", read, err)
	}
	if _, err := readWithThePushShapeBeforeAttempts(stagingAnswer(t, stagings, true)); err == nil || !strings.Contains(err.Error(), "attempt") {
		t.Fatalf("the reader before attempts=true read the answer to attempts=true (error %v), want its refusal of attempt", err)
	}
}

// The route reads attempts=true from the query: a push whose run end the bot has not read gives
// attempt 0 and no reruns. Without the parameter, or with attempts=false, it gives neither key.
func TestMergeBotStagingRouteGivesAttemptsOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	id := stagingDayRow(t, db, "acme/widgets", day, []mergebot.Member{})
	apitest.SeedExec(t, db, "intended push", `insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,intended_at) values ('acme/widgets',$1,1,$2,'first',$3)`,
		id, "automation/merge-bot/"+id.String()+"/1", day.Add(time.Minute))
	push := func(query string) map[string]any {
		t.Helper()
		report := botDayJSON(t, handler, "staging", "alice", "repo=acme/widgets&day=2026-12-07"+query)
		stagings, _ := report["stagings"].([]any)
		if len(stagings) != 1 {
			t.Fatalf("the day gives stagings %v, want the seeded one", report["stagings"])
		}
		pushes, _ := stagings[0].(map[string]any)["pushes"].([]any)
		if len(pushes) != 1 {
			t.Fatalf("the staging gives pushes %v, want the seeded one", pushes)
		}
		return pushes[0].(map[string]any)
	}
	asked := push("&attempts=true")
	if attempt, given := asked["attempt"]; !given || attempt != float64(0) {
		t.Errorf("with attempts=true an unread push gives attempt %v (given %t), want 0", attempt, given)
	}
	if reruns, given := asked["reruns"]; given {
		t.Errorf("with attempts=true a push with no rerun gives reruns %v, want none", reruns)
	}
	for _, query := range []string{"", "&attempts=false"} {
		plain := push(query)
		for _, key := range []string{"attempt", "reruns"} {
			if value, given := plain[key]; given {
				t.Errorf("the read %q gives %s %v, want no such key", query, key, value)
			}
		}
	}
}
