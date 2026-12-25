package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) attachAskStates(ctx context.Context, q store.Queryer, results []displaymodel.SearchResult, reader *displayTreeReader) error {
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

	rows, err := q.Query(ctx, `select `+docs.AskColumns+`, `+asks.NodeAnswerColumn("a")+` from asks a where a.id = any($1::uuid[])`, askIDs)
	if err != nil {
		return fmt.Errorf("load search ask states: %w", err)
	}
	defer rows.Close()
	var resolvedIDs []string
	for rows.Next() {
		var nodeAnswer []byte
		ask, err := docs.ScanAsk(rows, &nodeAnswer)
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

func attachItemAuthors(ctx context.Context, q store.Queryer, results []displaymodel.SearchResult) error {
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
	rows, err := q.Query(ctx, `
		select 'comment', id::text, author
		from comments where id = any($1::uuid[])
		union all
		select 'message', id::text, author from messages where id = any($2::uuid[])
	`, commentIDs, messageIDs)
	if err != nil {
		return fmt.Errorf("load search hit authors: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		var author model.Actor
		if err := rows.Scan(&kind, &id, &author); err != nil {
			return fmt.Errorf("scan search hit author: %w", err)
		}
		result := &results[indexByItem[[2]string{kind, id}]]
		result.Author = &author
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load search hit authors: %w", err)
	}
	return nil
}
