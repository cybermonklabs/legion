package mergebotgithub_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestLandWritesStackCallsOweTheWindowReadsOfTheLayersTheyNamed has each stack call of the merge
// bot owe the merge window a read of each pull request it named, with the reason stack_made
// (delivery.WindowRepairStackMade), so that the window's next repair pass reads the stack GitHub
// now answers: CreateStack owes every layer of the stack it made, and AddToStack each layer it
// added, also where GitHub's answer leaves the outcome unknown (a 409 or a 502), since GitHub may
// have changed the stack. In the controls, a call GitHub refused (a 422) and one that never reached
// GitHub (the proxy's 407 GRANT_NOT_LIVE) changed no stack and owe none. Where the owed reads cannot
// be recorded, the call still answers the stack GitHub made, with an error that names the reads,
// neither a refusal nor a call never sent, so that the landing reads the stack again.
// LandWrites.OweWindowReads, which the landing calls itself with the reason
// mergebot.WindowReadStackSeen (delivery.WindowRepairStackSeen), owes a read of exactly the pull
// requests it is given, with the reason it is given, under the repository's lower-case name, and
// calls GitHub for none.
func TestLandWritesStackCallsOweTheWindowReadsOfTheLayersTheyNamed(t *testing.T) {
	t.Parallel()
	if mergebot.WindowReadStackSeen != delivery.WindowRepairStackSeen {
		t.Errorf("the landing owes a stack it sees with the reason %q; the window repairs %q", mergebot.WindowReadStackSeen, delivery.WindowRepairStackSeen)
	}
	made := []string{"#7 stack_made, read owed true", "#8 stack_made, read owed true"}
	added := []string{"#9 stack_made, read owed true"}
	seen := []string{"#7 stack_seen, read owed true", "#9 stack_seen, read owed true"}
	for _, row := range []struct {
		name   string
		status int
		call   string
		away   bool
		answer string
		owed   []string
	}{
		{"a stack made", http.StatusCreated, "create", false, "stack 12, no error", made},
		{"layers added", http.StatusOK, "add", false, "no error", added},
		{"a 409 to make a stack", http.StatusConflict, "create", false, "stack 0, an unknown outcome", made},
		{"a 409 to add layers", http.StatusConflict, "add", false, "an unknown outcome", added},
		{"a 502 to make a stack", http.StatusBadGateway, "create", false, "stack 0, an unknown outcome", made},
		{"a stack made whose reads cannot be owed", http.StatusCreated, "create", true, "stack 12, the reads not owed", nil},
		{"layers added whose reads cannot be owed", http.StatusOK, "add", true, "the reads not owed", nil},
		{"reads the landing owes itself", 0, "owe", false, "no error", seen},
		{"control: a stack GitHub refused to make", http.StatusUnprocessableEntity, "create", false, "stack 0, a refusal", nil},
		{"control: layers GitHub refused to add", http.StatusUnprocessableEntity, "add", false, "a refusal", nil},
		{"control: a stack call that never reached GitHub", http.StatusProxyAuthRequired, "create", false, "stack 0, a call never sent", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := storetest.Open(t).Pool
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				if row.call == "owe" || r.Method != http.MethodPost || r.URL.Path != "/repos/acme/widgets/stacks" && r.URL.Path != "/repos/acme/widgets/stacks/12/add" {
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if row.status == http.StatusProxyAuthRequired {
					w.Header().Set("Cipher-Proxy-Forwarded", "false")
				}
				w.WriteHeader(row.status)
				switch {
				case row.status == http.StatusProxyAuthRequired:
					_, _ = fmt.Fprint(w, `{"code":"GRANT_NOT_LIVE","message":"the grant this tunnel was opened with has ended"}`)
				case row.status >= http.StatusBadRequest:
					_, _ = fmt.Fprint(w, `{"message":"Pull request #8 is already part of a stack"}`)
				default:
					_, _ = fmt.Fprint(w, `{"number":12,"base":{"ref":"main"},"open":true,"pull_requests":[]}`)
				}
			})
			if row.away {
				if _, err := pool.Exec(ctx, `alter table merge_window_repairs rename to merge_window_repairs_away`); err != nil {
					t.Fatal(err)
				}
			}
			writes := mergebotgithub.NewLandWrites(client, pool, &brokerGrants{})
			var answer string
			switch row.call {
			case "create":
				stack, err := writes.CreateStack(ctx, repo, []int{7, 8}, false)
				answer = fmt.Sprintf("stack %d, %s", stack, stackCallOutcome(err))
			case "add":
				answer = stackCallOutcome(writes.AddToStack(ctx, repo, 12, []int{9}, false))
			case "owe":
				answer = stackCallOutcome(writes.OweWindowReads(ctx, "Acme/Widgets", []int{7, 9}, mergebot.WindowReadStackSeen))
			}
			if row.away {
				if _, err := pool.Exec(ctx, `alter table merge_window_repairs_away rename to merge_window_repairs`); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := pool.Query(ctx, `select number, reason, read_owed from merge_window_repairs where repo = 'acme/widgets' order by number`)
			if err != nil {
				t.Fatal(err)
			}
			var owed []string
			for rows.Next() {
				var number int
				var reason string
				var readOwed bool
				if err := rows.Scan(&number, &reason, &readOwed); err != nil {
					t.Fatal(err)
				}
				owed = append(owed, fmt.Sprintf("#%d %s, read owed %t", number, reason, readOwed))
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if answer != row.answer || !slices.Equal(owed, row.owed) {
				t.Errorf("the stack call answered %q and left the window's repairs %q; want %q and %q", answer, owed, row.answer, row.owed)
			}
		})
	}
}

func stackCallOutcome(err error) string {
	var refusal *mergebot.MergeRefusal
	var notSent *mergebot.MergeNotSent
	switch {
	case err == nil:
		return "no error"
	case errors.As(err, &refusal):
		return "a refusal"
	case errors.As(err, &notSent):
		return "a call never sent"
	case strings.Contains(err.Error(), "owe the merge window reads of acme/widgets"):
		return "the reads not owed"
	default:
		return "an unknown outcome"
	}
}
