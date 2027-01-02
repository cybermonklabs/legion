package asking

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ApprovalReviewSnapshot names the open approval ask, a document it covers and every reviewed version.
// ExpectedWaitingOnPerson requires the ask still to wait on that person when supplied.
type ApprovalReviewSnapshot struct {
	AskID                   string
	ArtifactID              string
	Versions                map[string]int
	ExpectedWaitingOnPerson *string
}

// RecordApprovalReview answers the open request and records its document reviews in one transaction.
// Answer.EditedAt must name the request revision read, or be nil for a request never edited.
func (a *Asks) RecordApprovalReview(ctx context.Context, snapshot ApprovalReviewSnapshot, answer Answer, who model.Actor) (Written, error) {
	if err := RefuseAnswerer("approval", who, answer.ApproveOnly); err != nil {
		return Written{}, err
	}
	reason, err := approvalReason(answer)
	if err != nil {
		return Written{}, err
	}
	answer.Text = reason
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (Written, error) {
		return a.recordReview(ctx, snapshot, answer, who)
	})
}

func (a *Asks) recordReview(ctx context.Context, snapshot ApprovalReviewSnapshot, answer Answer, who model.Actor) (Written, error) {
	var written Written
	var appended []*model.Event
	var dismissed Dismissal
	var lock store.OwnerLock
	var owner store.Owner
	hold := func(ctx context.Context, tx store.Tx) error {
		artifact, err := docs.ArtifactMetadata(ctx, tx, snapshot.ArtifactID)
		if err != nil {
			return err
		}
		if artifact.Kind != "doc" {
			return apicode.Refuse(apicode.NotDocument, "only documents are reviewed")
		}
		owner = approvalArtifactOwner(artifact)
		askOwner := Owner{IssueKey: artifact.IssueKey}
		if askOwner.IssueKey == nil {
			askOwner.ArtifactID = &artifact.ID
		}
		lock, _, err = a.Server.HoldOwner(ctx, tx, askOwner)
		return err
	}
	committed, err := a.withDocuments(ctx, hold, nil, func(joined context.Context, tx store.Tx, ledger *docs.Ledger) error {
		request, err := snapshot.check(joined, tx, ledger, lock, owner)
		if err != nil {
			return err
		}
		if !sameText(answer.EditedAt, request.EditedAt) {
			return errAskEdited("answer")
		}
		if err := refuseMovedWaitingPerson(joined, tx, *request, snapshot.ExpectedWaitingOnPerson); err != nil {
			return err
		}
		answered, event, err := a.AnswerRequest(joined, tx, ledger, request.ID, answer.Selected, answer.Text, who, &dismissed)
		if err != nil {
			return err
		}
		reviews, err := a.Server.ReviewRequested(joined, tx, ledger, answered, *answered.Answer, who)
		written.Ask, appended = answered, append([]*model.Event{event}, reviews...)
		return err
	})
	if err != nil {
		return Written{}, err
	}
	dismissed.Note(ctx)
	written.Events, written.CommittedAt = stored(appended), committed
	return written, nil
}

func (snapshot ApprovalReviewSnapshot) check(ctx context.Context, tx store.Tx, ledger *docs.Ledger, lock store.OwnerLock, owner store.Owner) (*asks.Ask, error) {
	moved := apicode.Refuse(apicode.ReviewVersionMoved, "the approval request or its document versions changed; reread the request before reviewing it")
	if _, named := snapshot.Versions[snapshot.ArtifactID]; !named {
		return nil, moved
	}
	open, err := asks.OpenRequest(ctx, ledger.Asks, lock, snapshot.ArtifactID)
	if err != nil {
		return nil, err
	}
	if open == nil || open.ID != snapshot.AskID || open.Approval == nil || len(open.Approval.Documents) != len(snapshot.Versions) ||
		*store.OwnerOf(open.IssueKey, open.ArtifactID) != owner {
		return nil, moved
	}
	ids := slices.Sorted(maps.Keys(snapshot.Versions))
	for _, id := range ids {
		if entry := open.Approval.Document(id); entry == nil || entry.Version != snapshot.Versions[id] {
			return nil, moved
		}
	}
	if len(ids) > 1 {
		current, err := asks.OpenRequest(ctx, ledger.Asks, lock, ids...)
		if err != nil {
			return nil, err
		}
		if current == nil || current.ID != open.ID {
			return nil, moved
		}
	}
	for _, id := range ids {
		current, err := lockApprovalDocument(ctx, tx, owner, id, snapshot.Versions[id])
		if err != nil {
			return nil, err
		}
		if !current {
			return nil, moved
		}
	}
	return open, nil
}

func refuseMovedWaitingPerson(ctx context.Context, tx store.Tx, ask asks.Ask, expected *string) error {
	if expected == nil {
		return nil
	}
	facts, err := asks.FactsUnchecked(ctx, tx, ask.ID)
	if err != nil {
		return err
	}
	person, err := asks.WaitsOn(ctx, tx, ask)
	if err != nil {
		return err
	}
	if facts.Turn != "human" || person == "" || model.CanonicalLogin(person) != model.CanonicalLogin(*expected) {
		return apicode.Refuse(apicode.AskWaitingPersonChanged, "the ask no longer waits for the expected person")
	}
	return nil
}

// ApprovalCorrection binds a replacement answer to the complete set of reviews it corrects.
type ApprovalCorrection struct {
	Documents map[string]ApprovalCorrectionDocument
}

// ApprovalCorrectionDocument names one settled version and its current review.
type ApprovalCorrectionDocument struct {
	Version          int
	ExpectedReviewID string
}

// CorrectApproval replaces a person's approval answer and its document reviews in one transaction.
func (a *Asks) CorrectApproval(ctx context.Context, askID string, answer Answer, who model.Actor, correction ApprovalCorrection) (Written, error) {
	if answer.Replaces == nil {
		return Written{}, apicode.Refuse(apicode.InvalidAnswer, "expected_answer_at must name the current answer's timestamp")
	}
	reason, err := approvalReason(answer)
	if err != nil {
		return Written{}, err
	}
	answer.Text = reason
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (Written, error) {
		return a.answer(ctx, askID, answer, who, nil, &correction)
	})
}

func lockCorrectionDocuments(ctx context.Context, tx store.Tx, ask asks.Ask, expected map[string]ApprovalCorrectionDocument) error {
	moved := apicode.Refuse(apicode.ReviewVersionMoved, "the approval request, document versions or current reviews changed; reread them before correcting the approval")
	if ask.Approval == nil || len(expected) == 0 || len(ask.Approval.Documents) != len(expected) {
		return moved
	}
	owner := *store.OwnerOf(ask.IssueKey, ask.ArtifactID)
	for _, id := range slices.Sorted(maps.Keys(expected)) {
		want := expected[id]
		if document := ask.Approval.Document(id); document == nil || document.Version != want.Version {
			return moved
		}
		current, err := lockApprovalDocument(ctx, tx, owner, id, want.Version)
		if err != nil {
			return err
		}
		if !current {
			return moved
		}
		review, err := docs.NewestReview(ctx, tx, id)
		if err != nil {
			return err
		}
		if review == nil || review.ID != want.ExpectedReviewID || review.Version != want.Version ||
			review.Kind != docs.ReviewKindPerson || review.AskID == nil || *review.AskID != ask.ID {
			return moved
		}
	}
	return nil
}

func lockApprovalDocument(ctx context.Context, tx store.Tx, owner store.Owner, id string, version int) (bool, error) {
	artifact, err := docs.ArtifactMetadata(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if artifact.Kind != "doc" || artifact.DeletedAt != nil || artifact.Retired || approvalArtifactOwner(artifact) != owner {
		return false, nil
	}
	return docs.LockApprovalVersion(ctx, tx, id, version)
}

func approvalArtifactOwner(artifact model.Artifact) store.Owner {
	return *store.OwnerOf(artifact.IssueKey, &artifact.ID)
}

func approvalReason(answer Answer) (*string, error) {
	if answer.Text != nil {
		answer.Text = new(pmdoc.LineFeeds(*answer.Text))
	}
	_, reason, err := ReviewOf(answer.Selected, answer.Text)
	if err != nil || reason == nil {
		return reason, err
	}
	if length := text.Units16(*reason); length > contracts.DispatchEventBodyMax {
		return nil, apiform.CapExceeded("reason", length, contracts.DispatchEventBodyMax)
	}
	return reason, nil
}
