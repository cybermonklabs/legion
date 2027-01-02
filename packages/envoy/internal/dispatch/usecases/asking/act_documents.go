package asking

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (a *Asks) decideDocument(ctx context.Context, act Act, who model.Actor, read ReadAct) (Acted, error) {
	var document model.Artifact
	var lock store.OwnerLock
	hold := func(ctx context.Context, tx store.Tx) (err error) {
		for id := range act.Versions {
			if document, err = docs.ArtifactMetadata(ctx, tx, id); err != nil {
				return err
			}
		}
		owner := Owner{IssueKey: document.IssueKey}
		if owner.IssueKey == nil {
			owner.ArtifactID = &document.ID
		}
		lock, _, err = a.Server.HoldOwner(ctx, tx, owner)
		return err
	}
	return a.record(ctx, hold, read, func(
		ctx context.Context, tx store.Tx, ledger *docs.Ledger, _ *Acted, _ *Dismissal,
	) (func() string, []*model.Event, error) {
		if err := RefuseAnswerer("approval", who, act.ApproveOnly); err != nil {
			return nil, nil, err
		}
		version := act.Versions[document.ID]
		newest, err := docs.NewestPersonReview(ctx, tx, document.ID)
		if err != nil {
			return nil, nil, err
		}
		if newest != nil && newest.AskID == nil && newest.CarriesVersion == nil && newest.State == act.Outcome && newest.Version == version &&
			sameText(newest.Reason, act.Text) && isLogin(newest.Actor.ID, who) {
			return nil, nil, standing(newest.ID)
		}
		if err := refuseReplacedReview(ctx, tx, act, document.ID, newest, who); err != nil {
			return nil, nil, err
		}
		open, err := asks.OpenRequest(ctx, ledger.Asks, lock, document.ID)
		if err != nil {
			return nil, nil, err
		}
		if open != nil {
			return nil, nil, apicode.Refuse(apicode.ApprovalRequestMoved,
				"%s has an open approval request, %s: read it and decide on it in ask", document.Name, open.ID)
		}
		if err := refuseMovedText(ctx, tx, document, version); err != nil {
			return nil, nil, err
		}
		review, appended, err := a.Server.ReviewUnasked(ctx, tx, ledger, document, version, act.Outcome, act.Text, who)
		return func() string { return review.ID }, appended, err
	})
}

func refuseReplacedReview(ctx context.Context, tx store.Tx, act Act, document string, newest *model.ArtifactReview, who model.Actor) error {
	if act.Replaces == "" {
		return nil
	}
	replaced, err := docs.ReviewUnchecked(ctx, tx, act.Replaces)
	switch {
	case err != nil:
		return err
	case replaced == nil || replaced.ArtifactID != document || replaced.Kind != docs.ReviewKindPerson || replaced.AskID != nil && replaced.CarriesVersion == nil:
		return errNoAct(act.Replaces)
	case !isLogin(replaced.Actor.ID, who):
		return errAnotherPersonsAct()
	case replaced.CarriesVersion != nil:
		return refuseCarried(ctx, tx, *replaced)
	case newest == nil || newest.ID != replaced.ID:
		return errAnswerChanged()
	}
	return nil
}

func refuseMovedRequest(
	ctx context.Context, tx store.Tx, ledger *docs.Ledger, lock store.OwnerLock, act Act, ask asks.Ask, replaced *asks.Decision,
) error {
	requested := versionsOf(ask)
	ids := slices.Sorted(maps.Keys(requested))
	if !slices.Equal(ids, slices.Sorted(maps.Keys(act.Versions))) {
		return apicode.Refuse(apicode.ApprovalRequestMoved, "the approval request %s does not name the documents that this decision names: read it again", ask.ID)
	}
	open, err := asks.OpenRequest(ctx, ledger.Asks, lock, ids...)
	if err != nil {
		return err
	}
	if answers := replaced == nil; answers != (open != nil) || answers && open.ID != ask.ID {
		return apicode.Refuse(apicode.ApprovalRequestMoved, "a document of the approval request %s has another approval request: read the document again", ask.ID)
	}
	stands := true
	for _, id := range ids {
		document, err := docs.ArtifactMetadata(ctx, tx, id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err != nil || document.Kind != "doc" || document.DeletedAt != nil || document.Retired ||
			*store.OwnerOf(document.IssueKey, &document.ID) != *store.OwnerOf(ask.IssueKey, ask.ArtifactID) {
			return apicode.Refuse(apicode.ApprovalRequestMoved, "a document of the approval request %s is no longer there to review: read the request again", ask.ID)
		}
		if requested[id] != act.Versions[id] {
			return errTextMoved(document.Name, act.Versions[id], requested[id])
		}
		if err := refuseMovedText(ctx, tx, document, act.Versions[id]); err != nil {
			return err
		}
		if replaced == nil {
			continue
		}
		newest, err := docs.NewestPersonReview(ctx, tx, id)
		if err != nil {
			return err
		}
		given := newest != nil && sameText(newest.AskID, &ask.ID) && newest.CreatedAt.Equal(replaced.Recorded)
		if given && newest.CarriesVersion != nil {
			return refuseCarried(ctx, tx, *newest)
		}
		stands = stands && given
	}
	if !stands {
		return errAnswerChanged()
	}
	return nil
}

func refuseCarried(ctx context.Context, tx store.Tx, carried model.ArtifactReview) error {
	document, err := docs.ArtifactMetadata(ctx, tx, carried.ArtifactID)
	if err != nil {
		return err
	}
	text, err := docs.LockDecidedText(ctx, tx, carried.ArtifactID)
	if err != nil {
		return err
	}
	return apicode.Refuse(apicode.ReviewVersionMoved,
		"replaces names an approval of version %d of %s that Dispatch carried to version %d, and a carried approval is not corrected; the newest version is %d: read it and decide without replaces",
		*carried.CarriesVersion, document.Name, carried.Version, text.Newest)
}

func refuseMovedText(ctx context.Context, tx store.Tx, document model.Artifact, read int) error {
	text, err := docs.LockDecidedText(ctx, tx, document.ID)
	switch {
	case err != nil:
		return err
	case text.Newest == 0:
		return apicode.Refuse(apicode.ReviewVersionMoved, "%s has no version yet, and this decision names version %d", document.Name, read)
	case text.Newest != read:
		return errTextMoved(document.Name, read, text.Newest)
	case text.Edited:
		return apicode.Refuse(apicode.ReviewVersionMoved,
			"%s was edited after version %d, which this decision names, and the edit is not a version yet: read the document again in some seconds and decide on its new version",
			document.Name, read)
	}
	return nil
}

func errTextMoved(name string, read, newest int) error {
	if read > newest {
		return apicode.Refuse(apicode.ReviewVersionMoved, "%s has no version %d: its newest version is %d", name, read, newest)
	}
	return apicode.Refuse(apicode.ReviewVersionMoved,
		"%s was edited after version %d, which this decision names; its newest version is %d: read version %d and decide again", name, read, newest, newest)
}
