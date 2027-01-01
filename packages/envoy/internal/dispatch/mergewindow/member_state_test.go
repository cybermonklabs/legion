package mergewindow_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A member of a group that the merge bot tests or merges holds at any rank, and a draft holds
// nobody, so where a member was last read as a draft and its state is not read now, the window
// cannot tell whether it holds: #2 conflicts with #1, which the bot takes. Above or below #1, member
// #2 holds #1, and member #2 read as a draft holds nobody. Where member #2 was last read as a draft
// and the read of its state then failed, #1 is Not judged, and its line names #2's state as the fact
// that decides whether #2 holds it, also beside a third pull request whose unread checks decide
// another hold. A member last read as no draft holds on that read while its state is not read now.
// #2 outside every group, last read as a draft with its state not read now, holds nobody, as a draft
// whose state was not read does.
func TestAMemberWhoseDraftStateIsUnreadLeavesTheSubjectNotJudged(t *testing.T) {
	t.Parallel()
	const fact = "the GitHub facts of #2 at its current head and base"
	draft := func(p *mergewindow.PullRequest) { p.Draft = true }
	stateUnread := func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadState) }
	bot := func(s *mergewindow.Snapshot, member bool) {
		s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: {Take: true}}}
		if member {
			s.Bot.InFlight = []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}}
		}
	}
	for _, row := range []struct {
		name   string
		member bool
		change []func(*mergewindow.PullRequest)
		want   mergewindow.VerdictKind
	}{
		{"a member, no draft", true, nil, mergewindow.Held},
		{"a member read as a draft", true, []func(*mergewindow.PullRequest){draft}, mergewindow.Free},
		{"a member last read as a draft, its state now unread", true, []func(*mergewindow.PullRequest){draft, stateUnread}, mergewindow.NotJudged},
		{"a member last read as no draft, its state now unread", true, []func(*mergewindow.PullRequest){stateUnread}, mergewindow.Held},
		{"no member, last read as a draft, its state now unread", false, []func(*mergewindow.PullRequest){draft, stateUnread}, mergewindow.Free},
	} {
		for _, place := range []int{10, 40} {
			s := window(pull(1, issueAt("ACME", 20)), pull(2, issueAt("ACME", place), row.change...))
			bot(&s, row.member)
			h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads, 1)
			requireHolderOrFact(t, fmt.Sprintf("%s, #2 at place %d", row.name, place), h, v, row.want, 2, fact)
		}
	}
	for _, place := range []int{10, 40} {
		s := window(pull(1, issueAt("ACME", 30)), pull(2, issueAt("ACME", place), draft, stateUnread), pull(3, issueAt("ACME", 20), unreadChecks))
		bot(&s, true)
		edges := append(conflictEdges(headOf(1), headOf(2)), conflictEdges(headOf(1), headOf(3))...)
		h, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1)
		label := fmt.Sprintf("a member last read as a draft, its state now unread, at place %d, beside #3 whose checks are unread", place)
		requireHolderOrFact(t, label, h, v, mergewindow.NotJudged, 2, fact)
		requireHolderOrFact(t, label, h, v, mergewindow.NotJudged, 3, "the required checks of #3")
	}
}
