//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestTheShadowDayKeepsComparisonCoverageAsDiagnostics(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"control known failed cause", "no failed run", "failed cause unknown", "no tested match"} {
		t.Run(scenario, func(t *testing.T) {
			members := []mergebot.Member{{Number: 1, Head: "h1"}}
			cause := mergebot.RunCause{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "g1", At: shadowAt(2, 30), Verdict: "lands"}
			conclusion := "failure"
			want := []string{}
			switch scenario {
			case "no failed run":
				conclusion, want = "success", []string{"no_known_cause"}
			case "failed cause unknown":
				cause.Verdict, want = "unknown", []string{"groups_not_tested", "no_known_cause"}
			case "no tested match":
				members, want = append(members, mergebot.Member{Number: 2, Head: "h2"}), []string{"groups_not_tested"}
			}
			records := &shadowRecords{
				groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(1, 0), BaseSHA: "base", Size: 4, Mode: mergebot.ModePrint, Members: members}},
				reads:  []mergebot.QueueRead{shadowQueueRead(shadowAt(1, 59), "g1", 1)}, bases: map[string]string{"g1": "base"}, causes: []mergebot.RunCause{cause},
				outcomes: []mergebot.Outcome{shadowOutcome(1, mergebot.OutcomeLanded, shadowAt(2, 30), 101, "")},
			}
			handler, _ := shadowServer(t, records, []shadowRun{{id: 101, sha: "g1", created: shadowAt(2, 0), conclusion: conclusion}}, nil)
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow?repo="+shadowRepo+"&day="+shadowDay.Format(time.DateOnly), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("shadow response = %d %s", response.Code, response.Body.String())
			}
			var report struct {
				Failures    []delivery.MergeBotShadowFailureV2ForTest `json:"failures"`
				Diagnostics []struct {
					Kind   string `json:"kind"`
					Detail string `json:"detail"`
				} `json:"diagnostics"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Failures) != 0 {
				t.Errorf("an approved comparison day must stand: failures=%+v", report.Failures)
			}
			got := []string{}
			for _, diagnostic := range report.Diagnostics {
				if diagnostic.Detail == "" {
					t.Error("diagnostic has no explanation")
				}
				got = append(got, diagnostic.Kind)
			}
			if !slices.Equal(got, want) {
				t.Errorf("diagnostics=%v, want %v", got, want)
			}
		})
	}
}
