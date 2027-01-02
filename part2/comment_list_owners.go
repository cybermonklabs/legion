package conversations

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func refuseCommentList(ctx context.Context, in *comments.ListInput) error {
	sent, owner := in.Address().Query(), ""
	for _, key := range []string{"issue", "artifact", "ids"} {
		switch {
		case !sent.Has(key):
		case owner != "":
			return apicode.RefuseInput(key, apicode.InvalidInput, "%s and %s each name a list of their own: send one of issue, artifact and ids", owner, key)
		default:
			owner = key
		}
	}
	switch {
	case owner == "":
		return apicode.RefuseInput("issue", apicode.InvalidInput, "name whose comments to list: send one of issue, artifact and ids")
	case slices.Contains(in.Include, "replies") && in.ReplyTo == "" && owner != "ids":
		return apicode.RefuseInput("include", apicode.InvalidInput, "include=replies needs reply_to=none or ids: this list has each reply as a row of its own")
	}
	return apiform.RefuseFormAtCut(ctx, owner == "ids", "ids", "comments are read by their ids at the present only")
}

// commentListingOf is the list that in names, where the viewer sees the issue or the document.
func commentListingOf(ctx context.Context, q core.Queryer, viewer model.Viewer, in *comments.ListInput) (commentListing, error) {
	firstAlone := in.ReplyTo == "none"
	switch {
	case in.Artifact != "":
		return documentCommentListing(ctx, q, viewer, in.Artifact, firstAlone)
	case len(in.IDs) > 0:
		ids := make([]string, 0, len(in.IDs))
		for _, id := range in.IDs {
			if whole, valid := access.CanonicalID(id); valid {
				ids = append(ids, whole)
			}
		}
		who, _, admitted := core.AdmittedCallerIn(ctx)
		if !admitted {
			return commentListing{}, core.ErrNoAdmittedCaller
		}
		return commentsByID(who, viewer, ids, firstAlone), nil
	}
	held := false
	if project, _ := contracts.IssueProject(in.Issue); viewer.Reads(project) {
		var err error
		if held, err = core.IssueHeld(ctx, q, in.Issue); err != nil {
			return commentListing{}, err
		}
	}
	if !held {
		return commentListing{}, core.IssueNotFoundV2(in.Issue)
	}
	return commentsOfIssue(in.Issue, firstAlone), nil
}

var seenDocumentQuery = `
	select issue_key, session_id from artifacts
	where id = $1::uuid and (` + access.EveryRowSeen("$2") + ` or ` + access.DocumentClause("artifacts", "$2") + `)`

func documentCommentListing(ctx context.Context, q core.Queryer, viewer model.Viewer, id string, firstAlone bool) (commentListing, error) {
	document, valid := access.CanonicalID(id)
	if !valid {
		return commentListing{}, core.ArtifactNotFound()
	}
	owner := model.Artifact{ID: document}
	err := q.QueryRow(ctx, seenDocumentQuery, document, access.VisibilityArgument(viewer)).Scan(&owner.IssueKey, &owner.SessionID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return commentListing{}, core.ArtifactNotFound()
	case err != nil:
		return commentListing{}, fmt.Errorf("read whose document %s is: %w", document, err)
	case owner.IssueKey != nil:
		return commentsOnTheTextOf(*owner.IssueKey, document, firstAlone), nil
	}
	return commentsOfDocument(document, firstAlone), core.RefuseNoProjectDocument(core.ApiV2, owner)
}
