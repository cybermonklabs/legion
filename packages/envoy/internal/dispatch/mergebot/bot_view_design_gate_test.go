package mergebot_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// designGateReads is a staging store whose design gate read fails with err where it is set, and
// otherwise finds the gate published with the verdict open.
type designGateReads struct {
	mergebot.StagingStore
	open *bool
	err  error
}

func (designGateReads) IsLegionPR(context.Context, string, string, int, string) (bool, error) {
	return true, nil
}

func (s designGateReads) DesignGate(context.Context, string) (*bool, bool, bool, error) {
	if s.err != nil {
		return nil, false, false, s.err
	}
	return s.open, true, true, nil
}

// In stage mode the bot reads a pull request's design gate before its issue's results, and a gate
// read that fails is no closed gate: whether the bot would take the pull request is not known, so
// WouldTake answers it unread, naming the pull request, and the window frees no lower pull request
// that conflicts with it. The controls are a gate that reads closed, which the bot would not take,
// and one that reads open, which it would.
func TestMergeBotWouldTakeAnswersUnreadWhereTheDesignGateReadFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		gate   designGateReads
		take   bool
		unread bool
	}{
		{"a gate read that fails", designGateReads{err: errors.New("the database did not answer")}, false, true},
		{"control: a gate that reads closed", designGateReads{open: new(false)}, false, false},
		{"control: a gate that reads open", designGateReads{open: new(true)}, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModeStage}, Stagings: row.gate,
				Results: func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true}, nil
				}}
			pr := readyPull(1, 1)
			s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA, RequiredChecks: botRequired,
				PullRequests: []mergewindow.PullRequest{pr}}
			answer := mergebot.View{Bot: bot}.WouldTake(t.Context(), s, pr)
			take, unread := answer.Take, answer.Unread
			if take != row.take || (unread != "") != row.unread || row.unread && !strings.Contains(unread, "#1") {
				t.Fatalf("WouldTake answers take %t, unread %q; want take %t, unread %t naming #1", take, unread, row.take, row.unread)
			}
		})
	}
}
