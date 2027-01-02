package asking

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Answer is a person's answer to an ask.
type Answer struct {
	Selected []string
	Text     *string
	// EditedAt is when the ask that the person read was edited, or nil for one never edited.
	EditedAt *string
	// Replaces is the time of the answer that this one replaces, or nil for the first answer.
	Replaces *time.Time
	// ApproveOnly says that the person's credential answers approval requests alone.
	ApproveOnly bool
}

// Decline is a person's decline of an ask, with their trimmed note. Read is the version of the ask that
// they read, or nil where they name none: a decline that names none declines the version the ask holds.
type Decline struct {
	Note string
	Read *Version
}

// Version names a version of an ask's words: EditedAt is when they were edited, or nil for words never
// edited.
type Version struct {
	EditedAt *string
}

// Named are the sessions, the roles and the people that the text of the answer names. The answer of an
// approve-only credential names nobody.
func (answer Answer) Named(origins text.Origins) threads.Parties {
	var named threads.Parties
	if answer.Text != nil && !answer.ApproveOnly {
		threads.ReadParties(&named, map[string]struct{}{}, pmdoc.ReadBodyPartyReferences(*answer.Text, origins))
	}
	return named
}

// Answer answers an open ask, or replaces the person's own answer. The answer to an approval
// request is also a review of each document that the request names.
func (a *Asks) Answer(ctx context.Context, askID string, answer Answer, who model.Actor, read ReadBack) (Written, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (Written, error) {
		return a.answer(ctx, askID, answer, who, read)
	})
}

func (a *Asks) answer(ctx context.Context, askID string, answer Answer, who model.Actor, read ReadBack) (Written, error) {
	var written Written
	var appended []*model.Event
	var dismissed Dismissal
	named := answer.Named(a.Origins)
	var lock store.OwnerLock
	committed, err := a.withDocuments(ctx, a.holding(askID, ToChange, &lock), a.readingBack(read, &written.Ask.ID), func(joined context.Context, tx store.Tx, ledger *docs.Ledger) error {
		current, err := a.heldAsk(joined, ledger, lock, askID)
		if err != nil {
			return err
		}
		if err := RefuseAnswer(current.Ask, answer, who); err != nil {
			return err
		}
		given, err := answerNow(joined, ledger, answer.Selected, answer.Text, who)
		if err != nil {
			return err
		}
		answered := current.Ask
		answered.State, answered.Answer = asks.StateAnswered, &given
		if err := a.keepBlock(joined, current.Ask, answered, who); err != nil {
			return err
		}
		ending := asks.NowAnswered(given, who, named.Targets)
		if current.Ask.State == asks.StateAnswered {
			ending = asks.NowReanswered(given, who, named.Targets, asks.Given{User: current.Ask.Answer.User, At: *answer.Replaces})
		}
		ask, event, err := a.settle(joined, ledger, lock, current.Ask.ID, ending, who, &dismissed, func(ask asks.Ask) error {
			return a.Server.Mention(joined, tx, ledger, threads.Write{
				ThreadID: ask.ID, Kind: "ask", ItemKind: "ask", IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID,
				ID: ask.ID, At: given.At, Author: who,
			}, named.People, &written.People)
		})
		if err != nil {
			return err
		}
		written.Ask, appended = ask, []*model.Event{event}
		if ask.Kind != "approval" {
			return nil
		}
		reviews, err := a.Server.ReviewRequested(joined, tx, ledger, ask, given, who)
		appended = append(appended, reviews...)
		return err
	})
	if err != nil {
		return Written{}, err
	}
	dismissed.Note(ctx)
	written.Events, written.CommittedAt = stored(appended), committed
	return written, nil
}

// WithdrawAnswer takes back the person's answer, or reads back the same withdrawal on a retry. The answer
// to an approval request is taken back as any other, by a credential that may answer one: the request
// opens again, and the reviews that answer wrote stop standing (docs.ReviewStandsSQL). approveOnly says
// that the credential answers approval requests alone: it takes back its person's answer of an approval
// request, and its take-back of any other ask is refused, a repeat of one included.
func (a *Asks) WithdrawAnswer(ctx context.Context, askID string, expected time.Time, who model.Actor, approveOnly bool, read ReadBack) (Written, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (Written, error) {
		var written Written
		var event *model.Event
		var dismissed Dismissal
		var lock store.OwnerLock
		committed, err := a.withDocuments(ctx, a.holding(askID, ToChange, &lock), a.readingBack(read, &written.Ask.ID), func(joined context.Context, tx store.Tx, ledger *docs.Ledger) error {
			current, err := a.heldAsk(joined, ledger, lock, askID)
			if err != nil {
				return err
			}
			written.Ask = current.Ask
			if err := RefuseAnswerer(current.Ask.Kind, who, approveOnly); err != nil {
				return err
			}
			if current.Ask.State == asks.StateOpen {
				repeats, err := asks.RepeatsWithdrawal(joined, tx, askID, who, expected)
				if err != nil || repeats {
					return err
				}
			}
			if err := refuseAnswered(current.Ask, &expected); err != nil {
				return err
			}
			answer := current.Ask.Answer
			if answer == nil || !answer.At.Equal(expected) {
				return errAnswerChanged()
			}
			if model.CanonicalLogin(answer.User) != model.CanonicalLogin(who.ID) {
				return apicode.Refuse(apicode.NotAnswerer, "only the person who gave the current answer may take it back")
			}
			if current.Ask.Kind == "approval" {
				if err := a.Server.ReviewWithdrawn(joined, tx, current.Ask, *answer); err != nil {
					return err
				}
			}
			now, err := ledger.Now(joined)
			if err != nil {
				return err
			}
			open := current.Ask
			open.State, open.Answer = asks.StateOpen, nil
			if err := a.keepBlock(joined, current.Ask, open, who); err != nil {
				return err
			}
			ending := asks.NowAnswerWithdrawn(who, now, asks.Given{User: answer.User, At: expected})
			written.Ask, event, err = a.settle(joined, ledger, lock, askID, ending, who, &dismissed, nil)
			return err
		})
		if err != nil {
			return Written{}, err
		}
		dismissed.Note(ctx)
		written.CommittedAt = committed
		if event != nil {
			written.Events = stored([]*model.Event{event})
		}
		return written, nil
	})
}

// AnswerRequest answers an open approval request in the transaction of a review of its document. Its
// caller notes dismissed once it has committed.
func (a *Asks) AnswerRequest(
	ctx context.Context, tx store.Tx, ledger *docs.Ledger, askID string, selected []string, reason *string, who model.Actor, dismissed *Dismissal,
) (asks.Ask, *model.Event, error) {
	lock, err := a.Server.HoldAsk(ctx, tx, askID, ToChange)
	if err != nil {
		return asks.Ask{}, nil, err
	}
	current, err := a.heldAsk(ctx, ledger, lock, askID)
	if err != nil {
		return asks.Ask{}, nil, err
	}
	if err := refuseAnswered(current.Ask, nil); err != nil {
		return asks.Ask{}, nil, err
	}
	if _, _, err := ReviewOf(selected, reason); err != nil {
		return asks.Ask{}, nil, err
	}
	given, err := answerNow(ctx, ledger, selected, reason, who)
	if err != nil {
		return asks.Ask{}, nil, err
	}
	return a.settle(ctx, ledger, lock, current.Ask.ID, asks.NowAnswered(given, who, nil), who, dismissed, nil)
}

func answerNow(ctx context.Context, ledger *docs.Ledger, selected []string, text *string, who model.Actor) (model.AskAnswer, error) {
	at, err := ledger.Now(ctx)
	if selected == nil {
		selected = []string{}
	}
	return model.AskAnswer{User: who.ID, Selected: selected, Text: text, At: at.UTC(), Act: who.Act}, err
}

// Resolve closes an open ask without an answer. personPod says that who is a session on a
// person's pod, whose credential decides nothing for that person.
func (a *Asks) Resolve(ctx context.Context, askID, kind, reason string, who model.Actor, personPod bool, read ReadBack) (Written, error) {
	return a.close(ctx, askID, who, read, func(ask asks.Ask) error {
		return RefuseResolving(ask, who, personPod)
	}, func(time.Time) model.AskResolution {
		return asks.Resolution(kind, reason, who, time.Now())
	})
}

// Decline closes an open ask because the person asked does not want to decide it.
func (a *Asks) Decline(ctx context.Context, askID string, decline Decline, who model.Actor, read ReadBack) (Written, error) {
	return a.close(ctx, askID, who, read, func(ask asks.Ask) error {
		return RefuseDeclining(ask, decline)
	}, func(now time.Time) model.AskResolution {
		return asks.Resolution(model.AskResolutionDeclined, decline.Note, who, now)
	})
}

func (a *Asks) close(
	ctx context.Context, askID string, who model.Actor, read ReadBack, refuse func(asks.Ask) error, resolve func(now time.Time) model.AskResolution,
) (Written, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (Written, error) {
		return a.closeOnce(ctx, askID, who, read, refuse, resolve)
	})
}

func (a *Asks) closeOnce(
	ctx context.Context, askID string, who model.Actor, read ReadBack, refuse func(asks.Ask) error, resolve func(now time.Time) model.AskResolution,
) (Written, error) {
	var written Written
	var event *model.Event
	var dismissed Dismissal
	var lock store.OwnerLock
	committed, err := a.withDocuments(ctx, a.holding(askID, ToChange, &lock), a.readingBack(read, &written.Ask.ID), func(joined context.Context, _ store.Tx, ledger *docs.Ledger) error {
		current, err := a.heldAsk(joined, ledger, lock, askID)
		if err != nil {
			return err
		}
		if err := refuse(current.Ask); err != nil {
			return err
		}
		now, err := ledger.Now(joined)
		if err != nil {
			return err
		}
		resolution := resolve(now)
		closed := current.Ask
		closed.State = asks.StateResolved
		if err := a.keepBlock(joined, current.Ask, closed, who); err != nil {
			return err
		}
		written.Ask, event, err = a.settle(joined, ledger, lock, current.Ask.ID, asks.NowResolved(resolution), who, &dismissed, nil)
		return err
	})
	if err != nil {
		return Written{}, err
	}
	dismissed.Note(ctx)
	written.Events, written.CommittedAt = stored([]*model.Event{event}), committed
	return written, nil
}

func (a *Asks) settle(
	ctx context.Context, ledger *docs.Ledger, lock store.OwnerLock, askID string, ending asks.Ending, who model.Actor, dismissed *Dismissal,
	mention func(asks.Ask) error,
) (asks.Ask, *model.Event, error) {
	settled, event, err := asks.Settle(ctx, ledger.Asks, lock, askID, ending.Beside(func(settled asks.Ask) error {
		if mention != nil {
			if err := mention(settled); err != nil {
				return err
			}
		}
		return dismissOwnReply(ledger, settled, who, dismissed)
	}))
	if err != nil {
		return asks.Ask{}, nil, err
	}
	appended, err := a.appendAskEvent(ledger, event)
	return settled, appended, err
}

// Dismissal is how many threads the end of an ask took out of its writer's Reply list. The transaction
// fills it before it commits, and one that was rolled back took out none.
type Dismissal struct {
	threads int
	counted bool
}

// Note gives the count to the request's line in the access log, where the end of an ask counted.
func (d Dismissal) Note(ctx context.Context) {
	if d.counted {
		accesslog.NoteInboxDismissed(ctx, d.threads)
	}
}

func dismissOwnReply(ledger *docs.Ledger, settled asks.Ask, who model.Actor, dismissed *Dismissal) error {
	login := threads.DirectLogin(who)
	if login == "" {
		return nil
	}
	var endedAt time.Time
	switch {
	case settled.State == asks.StateAnswered && login == model.CanonicalLogin(settled.Answer.User):
		endedAt = settled.Answer.At
	case settled.Resolution != nil && settled.Resolution.Kind == model.AskResolutionDeclined:
		endedAt = settled.Resolution.At
	default:
		return nil
	}
	return ledger.Queue(func(b *store.WriteBatch) error {
		threads.DismissOwnReply(b, login, settled.ID, endedAt, func(count int) { *dismissed = Dismissal{threads: count, counted: true} })
		return nil
	})
}

func (a *Asks) keepBlock(ctx context.Context, ask, closed asks.Ask, who model.Actor) error {
	if ask.BlockID == nil {
		return nil
	}
	if err := a.Docs.SettleCopiesOf(ctx, ask); err != nil {
		return err
	}
	// kept for one release: stored-ask-state
	return a.Docs.KeepAskBlockInStep(ctx, closed, who)
}

func refuseAnswered(ask asks.Ask, replaces *time.Time) error {
	switch ask.State {
	case asks.StateOpen:
		if replaces != nil {
			return errAnswerChanged()
		}
	case asks.StateAnswered:
		if replaces == nil {
			return apicode.Refuse(apicode.AskClosed, "ask is already answered")
		}
	case asks.StateResolved:
		return apicode.Refuse(apicode.AskResolved, "ask is already resolved")
	default:
		return apicode.Refuse(apicode.AskStateInvalid, "ask has an invalid state")
	}
	return nil
}

func refuseEnded(ask asks.Ask) error {
	if ask.State == asks.StateAnswered {
		return apicode.Refuse(apicode.AskAnswered, "ask is already answered")
	}
	return refuseAnswered(ask, nil)
}

// RefuseResolving refuses to close the stored ask without an answer: one that ended already, and an
// approval request that another session than who asked for. personPod says that who is a session on a
// person's pod, whose credential decides nothing for that person.
func RefuseResolving(ask asks.Ask, who model.Actor, personPod bool) error {
	if err := apiform.RefuseLongWriter(who, graphstore.MaxAddressBytes); err != nil {
		return err
	}
	if err := refuseEnded(ask); err != nil {
		return err
	}
	if ask.Kind == "approval" && ofAnotherSession(ask, who) {
		if personPod {
			return apicode.Refuse(apicode.PersonPodToken, "%s",
				apiform.PersonPodRefusal("closing another session's approval request is the person's own decision"))
		}
		return apicode.Refuse(apicode.NotAuthor,
			"only the session that asked for an approval request, or a credential holding the person scope, may resolve or retract it")
	}
	return nil
}

// RefuseDeclining refuses to decline the stored ask: one that ended already, an approval request, and
// one edited since the version that the decline names.
func RefuseDeclining(ask asks.Ask, decline Decline) error {
	if err := refuseEnded(ask); err != nil {
		return err
	}
	if ask.Kind == "approval" {
		return apicode.Refuse(apicode.AskNotDeclinable,
			"an approval request is answered with %s or %s; it is not declined",
			docs.ApprovalOptionApprove, docs.ApprovalOptionRequestChanges)
	}
	if decline.Read != nil && !sameText(decline.Read.EditedAt, ask.EditedAt) {
		return errAskEdited("decline")
	}
	return nil
}

func errAnswerChanged() error {
	return apicode.Refuse(apicode.AskAnswerChanged, "the answer changed after you reviewed it; review the current answer and confirm your change")
}

func errAskEdited(confirm string) error {
	return apicode.Refuse(apicode.AskEdited, "the question changed after you reviewed it; review the latest version and confirm your %s", confirm)
}

// RefuseAnswer refuses an answer of who that the stored ask does not take.
func RefuseAnswer(ask asks.Ask, answer Answer, who model.Actor) error {
	if err := refuseAnswered(ask, answer.Replaces); err != nil {
		return err
	}
	if err := RefuseAnswerer(ask.Kind, who, answer.ApproveOnly); err != nil {
		return err
	}
	if !sameText(answer.EditedAt, ask.EditedAt) {
		return errAskEdited("answer")
	}
	if ask.State == asks.StateAnswered {
		switch {
		case ask.Kind == "approval":
			return apicode.Refuse(apicode.AskApprovalReview, "an approval is a review of a document version; record a new review on the document instead")
		case !ask.Answer.At.Equal(*answer.Replaces):
			return errAnswerChanged()
		case model.CanonicalLogin(ask.Answer.User) != model.CanonicalLogin(who.ID):
			return apicode.Refuse(apicode.NotAnswerer, "only the person who gave the current answer may change it")
		}
	}
	if ask.Kind == "approval" {
		_, _, err := ReviewOf(answer.Selected, answer.Text)
		return err
	}
	switch {
	case !ask.Multiple && len(answer.Selected) > 1:
		return apicode.Refuse(apicode.InvalidAnswer, "single-select asks accept at most one selected answer")
	case !areOptions(ask.Options, answer.Selected):
		return apicode.Refuse(apicode.InvalidAnswer, "selected answers must be ask option labels")
	case len(answer.Selected) == 0 && (answer.Text == nil || strings.TrimSpace(*answer.Text) == ""):
		return apicode.Refuse(apicode.InvalidAnswer, "answer requires a selected option or free-text answer")
	}
	return nil
}

// RefuseAnswerer refuses an answer to an ask of the kind from a credential that may not give it.
// approveOnly says that the credential answers approval requests alone.
func RefuseAnswerer(kind string, who model.Actor, approveOnly bool) error {
	if approveOnly {
		if err := RefuseApproveOnly(kind); err != nil {
			return err
		}
	}
	if kind == "approval" && !who.Act.Holds(model.ScopeApprove) {
		return &apicode.Refused{
			Code: apicode.OAuthScopeRequired, Scope: model.ScopeApprove,
			Message: "this request's credential does not hold the approve scope, which answering an approval request requires",
		}
	}
	return nil
}

// RefuseApproveOnly refuses an answer to an ask of the kind from an approve-only token.
func RefuseApproveOnly(kind string) error {
	if kind == "approval" {
		return nil
	}
	return apicode.Refuse(apicode.ApproveOnlyToken,
		"this request's credential is an approve-only token, which answers an approval request and no other ask, and this ask is a %s: nothing was recorded", kind)
}

// ReviewOf is the review that an answer to an approval request gives: its state and its reason.
func ReviewOf(selected []string, text *string) (string, *string, error) {
	if len(selected) != 1 {
		return "", nil, apicode.Refuse(apicode.InvalidAnswer, "an approval ask takes exactly one of Approve or Request changes")
	}
	var reason *string
	if text != nil {
		if trimmed := strings.TrimSpace(*text); trimmed != "" {
			reason = &trimmed
		}
	}
	switch selected[0] {
	case docs.ApprovalOptionApprove:
		return "approved", reason, nil
	case docs.ApprovalOptionRequestChanges:
		if reason == nil {
			return "", nil, apicode.Refuse(apicode.ReasonRequired, "requesting changes requires a reason")
		}
		return "changes_requested", reason, nil
	}
	return "", nil, apicode.Refuse(apicode.InvalidAnswer, "selected answers must be ask option labels")
}

func areOptions(options []model.AskOption, selected []string) bool {
	left := make(map[string]bool, len(options))
	for _, option := range options {
		left[option.Label] = true
	}
	for _, label := range selected {
		if !left[label] {
			return false
		}
		left[label] = false
	}
	return true
}

func sameText(one, other *string) bool {
	if one == nil || other == nil {
		return one == other
	}
	return *one == *other
}
