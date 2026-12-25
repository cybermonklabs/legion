package mergebot_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type designGateReads struct {
	mergebot.StagingStore
	approved bool
	err      error
}

func (designGateReads) IsLegionPR(context.Context, string, string, int, string) (bool, error) {
	return true, nil
}

func (s designGateReads) IssueApproved(context.Context, string) (bool, error) {
	return s.approved, s.err
}

// In stage mode the bot reads a pull request's issue's approval before its issue's results, and
// an approval read that fails is no missing approval: whether the bot would take the pull request
// is not known, so WouldTake answers it unread, naming the pull request, and the window frees no
// lower pull request that conflicts with it. The controls are a required approval Dispatch does
// not record, which the bot would not take, and an approval that lets the work merge, which it
// would.
func TestMergeBotWouldTakeAnswersUnreadWhereTheDesignGateReadFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		gate   designGateReads
		take   bool
		unread bool
	}{
		{"an approval read that fails", designGateReads{err: errors.New("the database did not answer")}, false, true},
		{"control: a required approval that is missing", designGateReads{}, false, false},
		{"control: an approval that lets the work merge", designGateReads{approved: true}, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModeStage}, Stagings: row.gate,
				Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
					return mergebot.IssueResults{Read: true}, nil
				}}
			pr := readyPull(1, 1)
			s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA, RequiredChecks: botRequired,
				PullRequests: []mergewindow.PullRequest{pr}}
			take, unread := mergebot.View{Bot: bot}.WouldTake(t.Context(), s, pr)
			if take != row.take || (unread != "") != row.unread || row.unread && !strings.Contains(unread, "#1") {
				t.Fatalf("WouldTake answers take %t, unread %q; want take %t, unread %t naming #1", take, unread, row.take, row.unread)
			}
		})
	}
}
