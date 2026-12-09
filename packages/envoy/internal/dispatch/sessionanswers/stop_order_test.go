package sessionanswers

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// commandOutcomesAt reads the session's answers, at the present or at a cut, and answers each
// listed item's command outcome by its id.
func commandOutcomesAt(t *testing.T, f *answersFixture, cut *time.Time, commandOutcomes bool) map[string]model.SessionAnswerCommandOutcome {
	t.Helper()
	ctx, since := t.Context(), f.now.Add(-72*time.Hour)
	if cut != nil {
		ctx, since = asof.WithCut(t.Context(), asof.CutAt(*cut)), cut.Add(-72*time.Hour)
	}
	items, err := List(ctx, f.database.Pool, answersReader, since, commandOutcomes)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]model.SessionAnswerCommandOutcome, len(items))
	for _, item := range items {
		got[item.ID] = item.CommandOutcome
	}
	return got
}

// A Stop that withdrew a command's attempt before the session stored a reply or a command outcome
// is the first writer: the command never ran, so the list reads it not sent from the withdrawal
// alone, as it reads the stopped receipt an older host left, and an ordinary Send withdrawn the
// same way stays unmarked. That holds for an attempt the session accepted and for one a Stop
// withdrew before any accept, whose row holds a withdrawal and no accept. A command whose
// withdrawn attempt a later attempt to the session followed reads that later attempt, which has no
// known outcome. At a cut before the withdrawal no command has a known outcome yet.
func TestAStopFirstCommandReadsNotSentFromItsWithdrawal(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	acceptedAt, withdrawnAt := at.Add(time.Second), at.Add(3*time.Second)
	target := "session:" + answersReader
	command := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	f.commandDelivery(command, 1, commandAttempt{mode: "steer", state: "sent", acceptedAt: &acceptedAt, receiptAt: at})
	ordinary := f.message(fixtureMessage{author: alice, body: "Please wait for the build.", target: &target, at: at})
	f.commandDelivery(ordinary, 1, commandAttempt{mode: "steer", state: "sent", acceptedAt: &acceptedAt, receiptAt: at})
	unaccepted := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	f.commandDelivery(unaccepted, 1, commandAttempt{mode: "steer", state: "sent", receiptAt: at})
	unacceptedOrdinary := f.message(fixtureMessage{author: alice, body: "Please wait for the deploy.", target: &target, at: at})
	f.commandDelivery(unacceptedOrdinary, 1, commandAttempt{mode: "aside", state: "sent", receiptAt: at})
	retried := f.message(fixtureMessage{author: alice, body: "!true", target: &target, at: at})
	f.commandDelivery(retried, 1, commandAttempt{mode: "steer", state: "sent", receiptAt: at})
	f.commandDelivery(retried, 2, commandAttempt{mode: "steer", state: "sent", receiptAt: withdrawnAt})
	f.exec(`update message_deliveries set withdrawn_at = $2 where message_id = any($1::uuid[]) and attempt = 1`,
		[]string{command.ID, ordinary.ID, unaccepted.ID, unacceptedOrdinary.ID, retried.ID}, withdrawnAt)
	f.send()

	for _, commandOutcomes := range []bool{true, false} {
		got := commandOutcomesAt(t, f, nil, commandOutcomes)
		for _, want := range []struct {
			name    string
			message *writtenMessage
			outcome model.SessionAnswerCommandOutcome
		}{
			{"the command withdrawn after its accept", command, model.SessionAnswerCommandNotSent},
			{"the ordinary Send withdrawn after its accept", ordinary, ""},
			{"the command withdrawn before any accept", unaccepted, model.SessionAnswerCommandNotSent},
			{"the ordinary Aside withdrawn before any accept", unacceptedOrdinary, ""},
			{"the command retried after its withdrawal", retried, model.SessionAnswerCommandNotKnown},
		} {
			if outcome, listed := got[want.message.ID]; !listed || outcome != want.outcome {
				t.Errorf("command_outcomes=%t: %s reads %q (listed %t), want %q", commandOutcomes, want.name, outcome, listed, want.outcome)
			}
		}
	}
	for _, tc := range []struct {
		name string
		cut  time.Time
		want model.SessionAnswerCommandOutcome
	}{
		{"before the withdrawal", withdrawnAt.Add(-time.Second), model.SessionAnswerCommandNotKnown},
		{"at the withdrawal", withdrawnAt, model.SessionAnswerCommandNotSent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := commandOutcomesAt(t, f, &tc.cut, true)
			for name, message := range map[string]*writtenMessage{"after its accept": command, "before any accept": unaccepted} {
				if got[message.ID] != tc.want {
					t.Errorf("the command withdrawn %s reads %q at the cut, want %q", name, got[message.ID], tc.want)
				}
			}
		})
	}
}

// A row that holds a reply or a command outcome beside a withdrawal - one an older writer or a row
// from before the first-writer rule can leave - reads the reply or the command outcome: either one
// means the Send reached the session, so it wins over the withdrawal. This holds before and after
// the reader learned to read a withdrawal, and for an attempt with no accept, whose reply proves
// no outcome and so reads not known rather than not sent.
func TestACombinedRowReadsItsReplyOrCommandOutcomeOverItsWithdrawal(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	acceptedAt, outcomeAt, withdrawnAt := at.Add(time.Second), at.Add(2*time.Second), at.Add(3*time.Second)
	target := "session:" + answersReader

	replied := f.message(fixtureMessage{author: alice, body: "/effort high", target: &target, at: at})
	reply := f.message(fixtureMessage{author: reader, body: "Thinking set to high.", target: &target, inReplyTo: replied, at: outcomeAt})
	f.commandDelivery(replied, 1, commandAttempt{mode: "steer", state: "sent", acceptedAt: &acceptedAt, reply: reply, receiptAt: at})

	reported := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	reportedReply := f.message(fixtureMessage{author: reader, body: "A reported result.", target: &target, inReplyTo: reported, at: outcomeAt})
	f.commandDelivery(reported, 1, commandAttempt{mode: "steer", state: "sent", acceptedAt: &acceptedAt, reply: reportedReply, receiptAt: at})

	refused := f.message(fixtureMessage{author: alice, body: "!true", target: &target, at: at})
	f.commandDelivery(refused, 1, commandAttempt{mode: "steer", state: "failed", acceptedAt: &acceptedAt,
		failure: "The host refused the shell command.", receiptAt: outcomeAt})

	unaccepted := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	unacceptedReply := f.message(fixtureMessage{author: reader, body: "/cost ran in this session and printed nothing.", target: &target, inReplyTo: unaccepted, at: outcomeAt})
	f.commandDelivery(unaccepted, 1, commandAttempt{mode: "steer", state: "sent", reply: unacceptedReply, receiptAt: at})

	f.exec(`update message_deliveries set command_outcome = 'refused', command_outcome_at = $2 where message_id = any($1::uuid[])`,
		[]string{reported.ID, refused.ID}, outcomeAt)
	f.exec(`update message_deliveries set withdrawn_at = $2 where message_id = any($1::uuid[])`,
		[]string{replied.ID, reported.ID, refused.ID, unaccepted.ID}, withdrawnAt)
	f.send()

	got := commandOutcomesAt(t, f, nil, true)
	for _, want := range []struct {
		name    string
		message *writtenMessage
		outcome model.SessionAnswerCommandOutcome
	}{
		{"a reply the host's words classify", replied, model.SessionAnswerCommandRan},
		{"a reply with a command outcome", reported, model.SessionAnswerCommandRefused},
		{"a host failure with a command outcome", refused, model.SessionAnswerCommandRefused},
		{"a reply to an attempt with no accept", unaccepted, model.SessionAnswerCommandNotKnown},
	} {
		if outcome, listed := got[want.message.ID]; !listed || outcome != want.outcome {
			t.Errorf("%s beside a withdrawal reads %q (listed %t), want %q", want.name, outcome, listed, want.outcome)
		}
	}
}
