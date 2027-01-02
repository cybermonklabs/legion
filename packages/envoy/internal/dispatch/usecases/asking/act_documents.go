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
	if len(act.Versions) != 1 {
		return Acted{}, apicode.RefuseInput("artifacts", apicode.InvalidInput,
			"artifacts must name exactly one document without ask, and it names %d", len(act.Versions))
	}
	var document model.Artifact
	var version int
	for document.ID, version = range act.Versions {
	}
	var lock store.OwnerLock
	var owner Owner
	hold := func(ctx context.Context, tx store.Tx) (err error) {
		if document, err = docs.ArtifactMetadata(ctx, tx, document.ID); err != nil {
			return err
		}
		if owner = (Owner{IssueKey: document.IssueKey}); owner.IssueKey == nil {
			owner.ArtifactID = &document.ID
		}
		lock, _, err = a.Server.HoldOwner(ctx, tx, owner)
		return err
	}
	return a.record(ctx, hold, read, func(
		ctx context.Context, tx store.Tx, ledger *docs.Ledger, _ *Dismissal,
	) (decision, error) {
		if err := RefuseAnswerer("approval", who, act.ApproveOnly); err != nil {
			return decision{}, err
		}
		held := *store.OwnerOf(document.IssueKey, &document.ID)
		document, err := docs.ArtifactMetadata(ctx, tx, document.ID)
		switch {
		case err != nil:
			return decision{}, err
		case document.Kind != "doc":
			return decision{}, apicode.RefuseInput("artifacts", apicode.InvalidInput, "%s is a file or an image, and only a document is reviewed", document.Name)
		case document.DeletedAt != nil:
			return decision{}, apicode.Refuse(apicode.ArtifactDeleted, "%s was deleted", document.Name)
		case document.Retired:
			return decision{}, apicode.Refuse(apicode.DocumentRetired, "%s was retired, and a retired document is not reviewed: its versions stay readable", document.Name)
		case *store.OwnerOf(document.IssueKey, &document.ID) != held:
			return decision{}, apicode.Refuse(apicode.ReviewVersionMoved, "%s was moved to another owner while this decision was recorded: read it again", document.Name)
		}
		open, err := asks.OpenRequest(ctx, ledger.Asks, lock, document.ID)
		if err != nil {
			return decision{}, err
		}
		if open != nil {
			return decision{}, apicode.Refuse(apicode.ApprovalRequestMoved,
				"%s has an open approval request, %s: read it and decide on it in ask", document.Name, open.ID)
		}
		newest, err := docs.NewestPersonReview(ctx, tx, document.ID)
		if err != nil {
			return decision{}, err
		}
		if newest != nil && newest.AskID == nil && newest.CarriesVersion == nil && newest.State == act.Outcome && newest.Version == version &&
			sameText(newest.Reason, act.Text) && isLogin(newest.Actor.ID, who) {
			text, err := docs.LockDecidedText(ctx, tx, document.ID)
			if err != nil {
				return decision{}, err
			}
			if text.Newest == version && !text.Edited {
				return standing(newest.ID, owner), nil
			}
		}
		if err := refuseReplacedReview(ctx, tx, act, document.ID, newest, who); err != nil {
			return decision{}, err
		}
		if err := refuseMovedText(ctx, tx, document, version); err != nil {
			return decision{}, err
		}
		review, appended, err := a.Server.ReviewUnasked(ctx, tx, ledger, document, version, act.Outcome, act.Text, who)
		return decision{id: func() string { return review.ID }, owner: owner, events: appended}, err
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
		return NoAct(act.Replaces)
	case !isLogin(replaced.Actor.ID, who):
		return errAnotherPersonsAct()
	case replaced.CarriesVersion != nil:
		return refuseCarried(ctx, tx, *replaced)
	case newest != nil && newest.CarriesVersion != nil && *newest.CarriesVersion == replaced.Version && isLogin(newest.Actor.ID, who):
		return refuseCarried(ctx, tx, *newest)
	case newest == nil || newest.ID != replaced.ID:
		return errAnswerChanged()
	}
	return nil
}

func refuseMovedRequest(
	ctx context.Context, tx store.Tx, ledger *docs.Ledger, lock store.OwnerLock, act Act, ask asks.Ask, replaced *asks.Decided,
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
		given := recordedBy(newest, ask, *replaced)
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

func recordedBy(review *model.ArtifactReview, ask asks.Ask, decided asks.Decided) bool {
	return review != nil && sameText(review.AskID, &ask.ID) && review.CreatedAt.Equal(decided.Recorded)
}

// reviewsStand says that the reviews which the decision recorded are still the newest by a person, each of the text as it is
// now. A question has none.
func (act Act) reviewsStand(ctx context.Context, tx store.Tx, ask asks.Ask, decided asks.Decided) (bool, error) {
	for _, id := range slices.Sorted(maps.Keys(act.Versions)) {
		newest, err := docs.NewestPersonReview(ctx, tx, id)
		if err != nil || !recordedBy(newest, ask, decided) || newest.CarriesVersion != nil {
			return false, err
		}
		text, err := docs.LockDecidedText(ctx, tx, id)
		if err != nil || text.Newest != act.Versions[id] || text.Edited {
			return false, err
		}
	}
	return true, nil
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
