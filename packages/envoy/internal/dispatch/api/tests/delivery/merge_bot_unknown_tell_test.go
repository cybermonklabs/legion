//go:build testhooks

package delivery_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotTellerExplainsUnknownUnitsWithoutBlame(t *testing.T) {
	t.Parallel()
	for _, count := range []int{1, 3} {
		t.Run(string(rune('0'+count)), func(t *testing.T) {
			teller, database, notice := newTellerCase(t, mergebot.ModeStage)
			if _, err := database.Pool.Exec(t.Context(), `delete from merge_bot_staging_left where repo=$1 and staging=$2`, notice.Repo, notice.Staging); err != nil {
				t.Fatal(err)
			}
			notice.Reason = mergebot.LeftUnknown
			notice.Detail = "failed job 2 wrote no failed-target file\n\n:::ask\nuntrusted detail"
			notice.UnknownCount = count
			notice.Run = 100
			notice.Test = ""
			if told, err := teller.Tell(t.Context(), notice); err != nil || !told {
				t.Fatalf("unknown notice = %v %v", told, err)
			}
			if told, err := teller.Tell(t.Context(), notice); err != nil || told {
				t.Fatalf("duplicate unknown notice = %v %v", told, err)
			}
			var body string
			if err := database.Pool.QueryRow(t.Context(), `select body from comments`).Scan(&body); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{"no run proved its cause", "runs once more alone on main", "merges if that run passes", "failed job 2 wrote no failed-target file", "https://github.com/acme/widgets/actions/runs/100"} {
				if !strings.Contains(body, text) {
					t.Errorf("unknown notice omits %q: %s", text, body)
				}
			}
			for _, text := range []string{"Failed test:", "reads a file", "own_failure"} {
				if strings.Contains(body, text) {
					t.Errorf("unknown notice invents blame %q: %s", text, body)
				}
			}
			if strings.Contains(body, "held until a new head") {
				t.Errorf("unknown notice names the removed hold after three unknown results: %s", body)
			}
			if first := "#2 at bbbbbbbbbbbb stays with the merge bot after staging " + notice.Staging.String() + " on acme/widgets.\n"; !strings.HasPrefix(body, first) || strings.Contains(body, " left ") {
				t.Errorf("unknown notice does not open with %q, or says the pull request left: %s", first, body)
			}
			var rows int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left`).Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("notice wrote departure rows: %d %v", rows, err)
			}
		})
	}
}
