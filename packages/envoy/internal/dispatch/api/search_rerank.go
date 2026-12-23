package api

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
)

const (
	searchRerankDepth      = 50
	searchRerankCharacters = 600
)

type SearchReranking struct {
	Client  rerank.Reranker
	Timeout time.Duration
}

// searchPage keeps indexed text in the statement result, never in the HTTP response.
// Only the search statement that won the hedge can send its inputs to the provider.
type searchPage struct {
	displaymodel.SearchResponse
	inputs []rerank.Input
}

func (p *searchPage) addRerankInput(kind, key, title, document, indexed string) {
	if p.inputs == nil {
		p.inputs = make([]rerank.Input, 0, searchRerankDepth)
	}
	p.inputs = append(p.inputs, rerank.Input{Kind: kind, OwnerKey: key, OwnerTitle: title, DocumentName: document, Text: indexed})
}

func (r SearchReranking) finishPage(ctx context.Context, params searchParameters, page *searchPage) error {
	if len(page.inputs) == 0 {
		return nil
	}
	started := time.Now()
	step := searchTraceOf(ctx).start(searchStepRerank)
	bound, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	positions, err := r.Client.Rerank(bound, params.text, page.inputs)
	outcome := "reranked"
	if err := ctx.Err(); err != nil {
		step.end(searchOutcomeCanceled)
		return err
	}
	deadline, _ := bound.Deadline()
	switch {
	case !time.Now().Before(deadline), errors.Is(err, context.DeadlineExceeded):
		outcome = searchOutcomeTimedOut
	case err != nil, !applySearchRerank(page, positions, params.ownKeys):
		outcome = searchOutcomeFailed
	}
	if outcome != "reranked" {
		page.RerankFallback = outcome
	}
	step.end(outcome)
	page.TookMS += time.Since(started).Milliseconds()
	start := min(params.offset, len(page.Results))
	end := min(params.offset+params.limit, len(page.Results))
	page.Results = page.Results[start:end]
	return nil
}

// Validate the entire permutation before touching the fused order. An omitted position keeps its
// place relative to the other omissions. The rows after the prefix are never moved.
func applySearchRerank(page *searchPage, positions []int, keys []string) bool {
	n := len(page.inputs)
	var present [searchRerankDepth]bool
	var order [searchRerankDepth]int
	for i, pos := range positions {
		if pos < 0 || pos >= n || present[pos] {
			return false
		}
		present[pos] = true
		order[i] = pos
	}
	next := len(positions)
	for pos, wasReturned := range present[:n] {
		if !wasReturned {
			order[next] = pos
			next++
		}
	}
	for i, pos := range order[:n] {
		if i != pos {
			placeSearchRerank(page, order[:n], keys)
			return true
		}
	}
	return true
}

func placeSearchRerank(page *searchPage, order []int, keys []string) {
	var issues = make(map[string]int)
	var documents = make(map[string]int)
	for i, pos := range order {
		input := page.inputs[pos]
		switch input.Kind {
		case "issue":
			issues[input.OwnerKey] = i
		case "document":
			if _, seen := documents[input.OwnerKey]; !seen && input.OwnerKey != "" {
				documents[input.OwnerKey] = i
			}
		}
	}
	var placed [searchRerankDepth]bool
	var sorted [searchRerankDepth]displaymodel.SearchResult
	n := 0
	appendResult := func(i int) {
		if !placed[i] {
			sorted[n] = page.Results[order[i]]
			placed[i] = true
			n++
		}
	}
	for _, key := range keys {
		if i, found := issues[key]; found {
			appendResult(i)
		}
	}
	for i, pos := range order {
		input := page.inputs[pos]
		if j, isBest := documents[input.OwnerKey]; input.Kind == "document" && isBest && i == j {
			if issue, found := issues[input.OwnerKey]; found && !placed[issue] {
				appendResult(issue)
				doc := page.Results[pos]
				sorted[n-1].Rank = doc.Rank
				copyRerankPassage(&sorted[n-1], doc)
			}
		}
		appendResult(i)
	}
	copy(page.Results, sorted[:n])

	// Keep the matched passage with an issue whose best document is on this page, even when
	// the issue already led by key or by the provider's order.
	end := min(page.Offset+page.Limit, len(page.Results))
	start := min(page.Offset, end)
	visible := page.Results[start:end]
	for i := range visible {
		if visible[i].Kind != "issue" {
			continue
		}
		for _, doc := range visible {
			if doc.Kind == "document" && doc.Owner.Key == visible[i].ID {
				copyRerankPassage(&visible[i], doc)
				break
			}
		}
	}
}

func copyRerankPassage(issue *displaymodel.SearchResult, doc displaymodel.SearchResult) {
	issue.Snippet = doc.Snippet
	issue.SnippetTree = doc.SnippetTree
	issue.SnippetTreeTaskComments = doc.SnippetTreeTaskComments
}
