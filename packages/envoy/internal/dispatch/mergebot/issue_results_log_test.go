package mergebot

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

// The group's record keeps reason codes alone (LeftOutReason), so the bot's log is where an
// operator reads what to fix when the gate fails a check no result can pass: the stored and asked
// heads of a stale head, and each check whose ci_repo Dispatch cannot read, with that value.
func TestTheBotLogsTheCausesTheGateNames(t *testing.T) {
	t.Parallel()
	pr := mergewindow.PullRequest{Number: 70, Head: "aaaa", Rank: mergewindow.DeliveryRank{HasIssue: true, IssueKey: "GATE-1"}}
	read := func(answer IssueResults) string {
		var logged bytes.Buffer
		b := &Bot{Log: slog.New(slog.NewTextHandler(&logged, nil)),
			Results: func(context.Context, string, string, string, string, int) (IssueResults, error) {
				return answer, nil
			}}
		if _, err := b.readIssue(t.Context(), "acme/widgets", false, pr, "aaaa", ""); err != nil {
			t.Fatalf("read the issue's results: %v", err)
		}
		return logged.String()
	}
	logged := read(IssueResults{Read: true, Failing: []string{"k1", "c2"},
		StaleHead:        &StaleHead{Stored: "bbbb", Asked: "aaaa"},
		UnreadableCIRepo: []UnreadableCIRepo{{Check: "c2", Value: "acme/.."}}})
	for _, want := range []string{"issue=GATE-1", "number=70", "stored_head=bbbb", "asked_head=aaaa", `unreadable_ci_repo="c2=acme/.."`} {
		if !strings.Contains(logged, want) {
			t.Errorf("the bot's log %q lacks %s", logged, want)
		}
	}
	if logged := read(IssueResults{Read: true, Failing: []string{"k1"}}); logged != "" {
		t.Errorf("the bot logged %q for results that name no cause; want nothing", logged)
	}
}
