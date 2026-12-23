package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

func (s *server) attachAskStates(ctx context.Context, q queryer, who model.Actor, results []displaymodel.SearchResult, reader *displayTreeReader) error {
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

	rows, err := q.Query(ctx, searchAskStatesQuery,
		askIDs, refs.VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load search ask states: %w", err)
	}
	defer rows.Close()
	var resolvedIDs []string
	for rows.Next() {
		var nodeAnswer []byte
		var scope *string
		ask, err := docs.ScanAsk(rows, &nodeAnswer, &scope)
		if err != nil {
			return fmt.Errorf("scan search ask state: %w", err)
		}
		node, err := asks.ReadNodeAnswer(nodeAnswer)
		if err != nil {
			return fmt.Errorf("read search ask %s: %w", ask.ID, err)
		}
		node.ApplyTo(&ask)
		if ask.State == "resolved" {
			resolvedIDs = append(resolvedIDs, ask.ID)
		}
		result := &results[indexByID[ask.ID]]
		result.Ask = &displaymodel.SearchAsk{
			State:      ask.State,
			Answer:     newAskAnswerWithTree(ask.Answer, reader),
			Resolution: newAskResolutionWithTree(ask.Resolution, reader),
		}
		result.Author = &ask.Author
		result.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load search ask states: %w", err)
	}

	if len(resolvedIDs) > 0 {
		answers, err := s.loadAskAnswersByAsk(ctx, q, resolvedIDs)
		if err != nil {
			return fmt.Errorf("load search ask answers: %w", err)
		}
		for _, id := range resolvedIDs {
			if history := answers[id]; len(history) > 0 {
				results[indexByID[id]].Ask.Answer = newAskAnswerWithTree(&history[len(history)-1], reader)
			}
		}
	}
	return nil
}

func attachItemAuthors(ctx context.Context, q queryer, who model.Actor, results []displaymodel.SearchResult) error {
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

// searchAskStatesQuery is attachAskStates' statement: the asks $1 names, each with its node's
// answer and its scope for the reader bound at $2 (askReaderScopeColumn).
var searchAskStatesQuery = `select ` + docs.AskColumns + `, ` + asks.NodeAnswerColumn("a") + `, ` + askReaderScopeColumn(2) + ` from asks a where a.id = any($1::uuid[])`

// searchHitAuthorsQuery is attachItemAuthors' statement: the author of each comment $1 names and
// each message $2 names, each with its scope for the reader bound at $3 (refs.ScopeColumn).
var searchHitAuthorsQuery = `
		select 'comment', c.id::text, c.author, ` + refs.ScopeColumn("comment", "c.id", "$3") + ` from comments c where c.id = any($1::uuid[])
		union all
		select 'message', m.id::text, m.author, ` + refs.ScopeColumn("message", "m.id", "$3") + ` from messages m where m.id = any($2::uuid[])
	`
