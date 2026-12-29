package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func nameSearchHitDocuments(results []displaymodel.SearchResult) {
	for index := range results {
		scope := model.TextScope{Named: true}
		if results[index].Kind == "artifact" {
			scope.Document = results[index].ID
		}
		results[index].NamedDocument = model.NamedDocumentOf(scope)
	}
}

func (s *server) attachAskStates(ctx context.Context, q core.Queryer, who model.Actor, results []displaymodel.SearchResult, reader *texttrees.Reader) error {
	indexByID := map[string]int{}
	var askIDs []string
	for index := range results {
		if results[index].Kind == "ask" {
			indexByID[results[index].ID] = index
			askIDs = append(askIDs, results[index].ID)
		}
	}
	if len(askIDs) == 0 {
		return nil
	}

	hits, err := asks.EndingsUnchecked(ctx, q, who, askIDs)
	if err != nil {
		return fmt.Errorf("load search ask states: %w", err)
	}
	var resolvedIDs []string
	for _, hit := range hits {
		if hit.State == asks.StateResolved {
			resolvedIDs = append(resolvedIDs, hit.ID)
		}
		result := &results[indexByID[hit.ID]]
		result.Ask = &displaymodel.SearchAsk{
			State:      hit.State,
			Answer:     texttrees.NewAskAnswer(hit.Answer, reader),
			Resolution: newAskResolutionWithTree(hit.Resolution, reader),
		}
		result.Author = &hit.Author
		result.NamedDocument = model.NamedDocumentOf(hit.Scope)
	}

	if len(resolvedIDs) > 0 {
		answers, err := asks.AnswersUnchecked(ctx, q, resolvedIDs)
		if err != nil {
			return fmt.Errorf("load search ask answers: %w", err)
		}
		for _, id := range resolvedIDs {
			if history := answers[id]; len(history) > 0 {
				results[indexByID[id]].Ask.Answer = texttrees.NewAskAnswer(&history[len(history)-1], reader)
			}
		}
	}
	return nil
}

func attachItemAuthors(ctx context.Context, q core.Queryer, who model.Actor, results []displaymodel.SearchResult) error {
	indexByItem := map[[2]string]int{}
	var commentIDs, messageIDs []string
	for index, result := range results {
		switch result.Kind {
		case "comment":
			commentIDs = append(commentIDs, result.ID)
		case "message":
			messageIDs = append(messageIDs, result.ID)
		default:
			continue
		}
		indexByItem[[2]string{result.Kind, result.ID}] = index
	}
	if len(indexByItem) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, searchHitAuthorsQuery, commentIDs, messageIDs, refs.VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load search hit authors: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		var author model.Actor
		var scope *string
		if err := rows.Scan(&kind, &id, &author, &scope); err != nil {
			return fmt.Errorf("scan search hit author: %w", err)
		}
		result := &results[indexByItem[[2]string{kind, id}]]
		result.Author = &author
		result.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load search hit authors: %w", err)
	}
	return nil
}

var searchHitAuthorsQuery = `
		select 'comment', c.id::text, c.author, ` + refs.ScopeColumn("comment", "c.id", "$3") + ` from comments c where c.id = any($1::uuid[])
		union all
		select 'message', m.id::text, m.author, ` + refs.ScopeColumn("message", "m.id", "$3") + ` from messages m where m.id = any($2::uuid[])
	`
