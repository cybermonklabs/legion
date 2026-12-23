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

// nameSearchHitDocuments names, on every hit of a search page, the document its snippet resolves
// against before the reads below name the comments', the messages' and the asks': a document hit
// its own id, which its text resolves against, and every other hit none. A comment, message or ask
// hit whose row is gone by the time it is read keeps none.
func nameSearchHitDocuments(results []displaymodel.SearchResult) {
	for index := range results {
		scope := model.TextScope{Named: true}
		if results[index].Kind == "artifact" {
			scope.Document = results[index].ID
		}
		results[index].NamedDocument = model.NamedDocumentOf(scope)
	}
}

// attachAskStates sets Ask, in place, on every ask hit of a search page: the ask's state, its
// answer and its resolution, read off its node (asks.NodeAnswerColumn, asks.NodeAnswer.ApplyTo), as
// every read of an answer reads them (R3), Author, the ask's asker, from its row, and the document
// its texts resolve against for who (askReaderScopeColumn). A resolved ask's answer is the last
// one its ask.answered events recorded (loadAskAnswersByAsk), since a resolved ask holds no answer
// in the shape every ask read gives it, and one that document settlement retracted while it was
// answered keeps its answer nowhere else; those events are read only when the page holds a
// resolved ask. One query reads every ask hit's row and node, and a page with no ask hit reads
// nothing. An ask removed after the search ran has no row left and keeps Ask and Author nil.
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

// attachItemAuthors sets Author, in place, on every comment hit and message hit of a search page:
// who wrote the item, read from its row, so a reader of the hit alone can say who said it, and the
// document its body resolves against for who (refs.ScopeColumn). One query reads every such hit's
// row, and a page with neither kind reads nothing. An item removed after the search ran has no row
// left and keeps Author nil. An ask hit's author is read with its state (attachAskStates).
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
