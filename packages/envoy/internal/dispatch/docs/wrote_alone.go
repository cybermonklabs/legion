package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OnlyBy reports whether authors, whom a stored write names, are sender alone: one session, whose id its
// credential proved for that write and proves for this one.
func OnlyBy(authors []model.Actor, sender model.Actor) bool {
	return len(authors) > 0 && provenSession(sender) && !slices.ContainsFunc(authors, func(author model.Actor) bool {
		return !author.Proven || !author.SameAs(sender)
	})
}

func provenSession(actor model.Actor) bool { return actor.Proven && actor.Kind == "session" }

const namedAloneQuery = `
	select ` + historyGenerationSQL + ` = 0
		and exists (select from artifact_versions v where v.artifact_id = $1 and v.authors <> '[]'::jsonb)
		and not exists (
			select from artifact_versions v cross join lateral jsonb_array_elements(v.authors) author
			where v.artifact_id = $1 and not author @> $2::jsonb)`

var endedByQuery = `
	select count(distinct a.block_id)
	from ` + askrows.Unchecked(askrows.BlockArtifactID, askrows.BlockID, askrows.RowResolution) + ` a
	where a.block_artifact_id = $1 and a.block_id = any($2::text[]) and a.row_resolution->'actor' @> $3::jsonb`

func (s *Service) wroteAlone(ctx context.Context, q store.Queryer, artifactID string, tree *pmdoc.Node, pending []model.Actor, sender model.Actor) (bool, error) {
	if !provenSession(sender) || len(pending) > 0 && !OnlyBy(pending, sender) {
		return false, nil
	}
	ended, unnamed := actsInTree(tree)
	if unnamed {
		return false, nil
	}
	encoded, err := json.Marshal(model.Actor{Kind: sender.Kind, ID: sender.ID, Proven: true})
	if err != nil {
		return false, fmt.Errorf("encode the session that replaces a document: %w", err)
	}
	var alone bool
	if err := q.QueryRow(ctx, namedAloneQuery, artifactID, string(encoded)).Scan(&alone); err != nil {
		return false, fmt.Errorf("read whether one session alone wrote a document: %w", err)
	}
	if !alone || len(ended) == 0 {
		return alone, nil
	}
	var own int
	if err := q.QueryRow(ctx, endedByQuery, artifactID, ended, string(encoded)).Scan(&own); err != nil {
		return false, fmt.Errorf("read who ended the questions of a document: %w", err)
	}
	return own == len(ended), nil
}

func actsInTree(tree *pmdoc.Node) (ended []string, unnamed bool) {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		switch {
		case node.Type == decisionType:
			unnamed = unnamed || slices.ContainsFunc(decisionServerAttributes(), func(name string) bool { return node.Attrs.Block[name] != nil })
		case pmdoc.TypeWaitsOnPerson(node.Type) && endedAskBlock(node):
			if _, copied := pmdoc.AskOf(node).CopiedFrom(); copied {
				unnamed = true
			} else {
				ended = append(ended, node.ID())
			}
		}
		return !unnamed
	})
	return ended, unnamed
}

// kept for one release: stored-ask-state
func endedAskBlock(node *pmdoc.Node) bool {
	view := pmdoc.AskOf(node)
	state, held := view.State()
	_, answered := view.AnsweredBy()
	return held && state != pmdoc.AskStateOpen || answered || holdsAnswerWords(node)
}

func (s *Service) wroteStandingAlone(ctx context.Context, artifactID string, sender model.Actor) (alone bool, err error) {
	if !provenSession(sender) {
		return false, nil
	}
	tree, err := s.docTree(ctx, artifactID)
	if err != nil {
		return false, err
	}
	err = s.store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		pending, err := s.capturePendingAuthors(ctx, tx, artifactID, nil, nil, everyCredit)
		if err != nil {
			return err
		}
		alone, err = s.wroteAlone(ctx, tx, artifactID, tree, actorSlice(pending.authors), sender)
		return err
	})
	return alone, err
}
