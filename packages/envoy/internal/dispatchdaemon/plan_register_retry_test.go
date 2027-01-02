package dispatchdaemon

import (
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestPlanRegisterRetriesLookupReads(t *testing.T) {
	const issuePath = "/api/v2/issues/DSP-1"
	const artifactsPath = "/api/v1/issues/DSP-1/artifacts"
	const issueAnswer = `{"key":"DSP-1","artifacts":[{"id":"` + testArtifact + `","slug":"plan-md","name":"plan.md"}]}`
	const artifactsAnswer = `[{"id":"` + testArtifact + `","slug":"plan-md","name":"plan.md"}]`
	for _, route := range []struct {
		name string
		path string
	}{
		{"issue", issuePath},
		{"artifact_list", artifactsPath},
	} {
		for _, scenario := range []struct {
			name     string
			attempts int
			pauses   []time.Duration
			succeeds bool
		}{
			{"recovers", 2, []time.Duration{time.Second}, true},
			{"exhausted", 5, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}, false},
		} {
			t.Run(route.name+"/"+scenario.name, func(t *testing.T) {
				cli, _, daemon, dispatch := setupClient(t, nil)
				clock := &planLookupClock{}
				cli.Clock = clock
				attempts := 0
				dispatch.answer = func(r *http.Request) (int, string) {
					daemon.check(t, 0, 0)
					if r.URL.Path == route.path {
						attempts++
						if !scenario.succeeds || attempts == 1 {
							return http.StatusServiceUnavailable, `{"code":""}`
						}
					}
					switch r.URL.Path {
					case issuePath:
						if route.path == artifactsPath {
							return http.StatusOK, `{"key":"DSP-1","artifacts":[]}`
						}
						return http.StatusOK, issueAnswer
					case artifactsPath:
						return http.StatusOK, artifactsAnswer
					default:
						t.Fatalf("unexpected lookup path %q", r.URL.Path)
						return 0, ""
					}
				}
				_, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan})
				if attempts != scenario.attempts || !reflect.DeepEqual(clock.pauses, scenario.pauses) {
					t.Errorf("lookup attempts = %d, pauses = %v, want %d and %v", attempts, clock.pauses, scenario.attempts, scenario.pauses)
				}
				if scenario.succeeds {
					if err != nil {
						t.Error(err)
					}
					wantCall(t, daemon, planWritePath, basePlanBody+`}`)
					return
				}
				wantError(t, err, 1, "PLAN_LOOKUP_FAILED", route.path)
				daemon.check(t, 0, 0)
			})
		}
	}
}

type planLookupClock struct {
	testClock
	pauses []time.Duration
}

func (c *planLookupClock) After(pause time.Duration) <-chan time.Time {
	if pause == 45*time.Second {
		return c.testClock.After(pause)
	}
	c.pauses = append(c.pauses, pause)
	elapsed := make(chan time.Time, 1)
	elapsed <- c.Now().Add(pause)
	return elapsed
}
