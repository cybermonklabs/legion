package conversationnodes

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lockSelectedAnswers(ctx context.Context, tx pgx.Tx, viewer model.Viewer, issue, project string, ops []prepared) error {
	var selected []prepared
	for _, op := range ops {
		if op.Selection != nil {
			selected = append(selected, op)
		}
	}
	if len(selected) == 0 {
		return nil
	}
	// Catch-up locks the ask row before its graph head. Take selected rows in that same
	// order before opening the graph plan, with a stable order across batch requests.
	slices.SortFunc(selected, func(a, b prepared) int { return strings.Compare(a.parent.ID, b.parent.ID) })
	for _, op := range selected {
		placement := graphstore.SourcePlacement{
			Issue: issue, Kind: op.node.Kind, ParentKind: op.parent.Kind, ParentID: op.parent.ID, Serves: op.serves,
		}
		if err := graphstore.CheckSource(ctx, tx, placement); err != nil {
			return err
		}
		var sourceIssue string
		err := tx.QueryRow(ctx, `select a.issue_key from asks a join issues i on i.key=a.issue_key
			where a.id=$1 and ($2::boolean or i.project_key=$3 or i.project_key=any($4::text[]))`,
			op.parent.ID, viewer.All, project, viewer.Sees).Scan(&sourceIssue)
		if errors.Is(err, pgx.ErrNoRows) {
			return graphstore.ConversationNeedsSource(op.node.Kind)
		}
		if err != nil {
			return err
		}
		tag, err := store.ExecLockWaitTag(ctx, tx, `select 1 from asks where id=$1 and issue_key=$2 for share`,
			op.parent.ID, sourceIssue)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return graphstore.ConversationNeedsSource(op.node.Kind)
		}
	}
	return nil
}

func selectedRange(ctx context.Context, tx pgx.Tx, actor model.Actor, project string, placement graphstore.SourcePlacement, selection Selection) (pmdoc.Range, error) {
	credential, err := access.CredentialArgument(actor)
	if err != nil {
		return pmdoc.Range{}, err
	}
	var answer *model.AskAnswer
	err = tx.QueryRow(ctx, `with source_viewer as materialized (select `+access.ResolveArgumentSQL("$2")+` as arg)
		select a.answer from asks a join issues i on i.key=a.issue_key
		join projects p on p.key=i.project_key cross join source_viewer
		where a.id=$1 and (i.project_key=$3 or p.visibility='public')
			and `+access.ProjectClause("i.project_key", "source_viewer.arg"),
		placement.ParentID, credential, project).Scan(&answer)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return pmdoc.Range{}, err
	}
	if answer == nil {
		return pmdoc.Range{}, graphstore.ConversationNeedsSource(placement.Kind)
	}
	if !answer.At.Equal(selection.AnswerAt) {
		return pmdoc.Range{}, &Refusal{Code: Changed, Detail: "the source answer changed since the words were selected", CurrentRevision: answer.At.Format(time.RFC3339Nano)}
	}
	words := ""
	if selection.Choice != nil {
		if *selection.Choice >= len(answer.Selected) {
			return pmdoc.Range{}, refuse(InputInvalid, "the source answer has no selected option %d", *selection.Choice)
		}
		words = answer.Selected[*selection.Choice]
	} else if answer.Text != nil {
		words = *answer.Text
	}
	document, err := pmdoc.Parse(words)
	if err != nil {
		return pmdoc.Range{}, refuse(InputInvalid, "the source answer cannot be read as Markdown: %v", err)
	}
	span, err := pmdoc.NewQuoteFinder(document).FindPlain(selection.Quote, &selection.Occurrence)
	if err != nil {
		return pmdoc.Range{}, refuse(InputInvalid, "the source answer does not contain occurrence %d of the selected words", selection.Occurrence)
	}
	return span, nil
}
