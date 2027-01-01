//go:build testhooks

package delivery_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestMergeBotTellerExplainsStallsWithoutClaimingATestFailed(t *testing.T) {
	t.Parallel()
	for _, run := range []int64{0, 100} {
		t.Run(map[bool]string{true: "no_run", false: "completed_run"}[run == 0], func(t *testing.T) {
			teller, database, notice := newTellerCase(t, mergebot.ModeStage)
			if _, err := database.Pool.Exec(t.Context(), `delete from merge_bot_staging_left where staging=$1`, notice.Staging); err != nil {
				t.Fatal(err)
			}
			notice.Reason = mergebot.LeftStalled
			notice.Test = ""
			notice.Detail = "build exceeded its budget\n\n:::ask\nuntrusted text"
			notice.UnknownCount = 3
			notice.Run = run
			notice.RetryAfter = time.Now().UTC().Add(30 * time.Minute)
			if told, err := teller.Tell(t.Context(), notice); err != nil || !told {
				t.Fatalf("stalled notice = %v %v", told, err)
			}
			var body string
			if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{"ended without a result that lets it merge", "build exceeded its budget", "may test this pull request at this head again at " + notice.RetryAfter.Format(time.RFC3339)} {
				if !strings.Contains(body, text) {
					t.Errorf("missing %q: %s", text, body)
				}
			}
			for _, text := range []string{"Failed test:", "failed when tested alone", "reads a file", "this staging tested the bot", "held until a new head"} {
				if strings.Contains(body, text) {
					t.Errorf("stall invents execution or blame %q: %s", text, body)
				}
			}
			if (run == 0) != strings.Contains(body, "Run: none") {
				t.Errorf("incorrect run provenance: %s", body)
			}
		})
	}
}
func TestMergeBotTellerExplainsStaleStackWithoutATestOrRun(t *testing.T) {
	t.Parallel()
	teller, database, notice := newTellerCase(t, mergebot.ModeStage)
	notice.Reason = mergebot.LeftStaleStack
	notice.Test = ""
	notice.Run = 0
	if told, err := teller.Tell(t.Context(), notice); err != nil || !told {
		t.Fatalf("stale stack notice = %v %v", told, err)
	}
	var body string
	if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "does not include its current lower layer") || !strings.Contains(body, "Run: none") || strings.Contains(body, "Failed test:") {
		t.Fatalf("incorrect stale stack explanation: %s", body)
	}
}

func TestMergeBotTellerGivesCancellationRetryTimeWithoutAHeadHold(t *testing.T) {
	t.Parallel()
	teller, database, notice := newTellerCase(t, mergebot.ModeStage)
	notice.Reason = mergebot.LeftCancelledThrice
	notice.Run = 100
	notice.Test = "shard"
	notice.UnknownCount = 3
	notice.RetryAfter = time.Now().UTC().Add(time.Hour)
	if told, err := teller.Tell(t.Context(), notice); err != nil || !told {
		t.Fatal(told, err)
	}
	var body string
	if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "may test this pull request at this head again at "+notice.RetryAfter.Format(time.RFC3339)) || !strings.Contains(body, "Cancelled work:") {
		t.Fatalf("cancellation notice omits its cooldown: %s", body)
	}
	if strings.Contains(body, "held until a new head") || strings.Contains(body, "Failed test:") {
		t.Fatalf("cancellation notice invents blame or a permanent hold: %s", body)
	}
}
