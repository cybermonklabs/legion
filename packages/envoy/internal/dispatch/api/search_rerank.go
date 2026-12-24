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
	inputs     []rerank.Input
	passageIDs []string
	reordered  bool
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
	start := min(params.offset, len(page.Results))
	end := min(params.offset+params.limit, len(page.Results))
	page.Results = page.Results[start:end]
	page.showRerankPassages(start)
	step.end(outcome)
	page.TookMS += time.Since(started).Milliseconds()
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
			page.reordered = true
			return true
		}
	}
	return true
}

func placeSearchRerank(page *searchPage, order []int, keys []string) {
	var issues = make(map[string]int)
	for i, pos := range order {
		input := page.inputs[pos]
		if input.Kind == "issue" {
			issues[input.OwnerKey] = i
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
		if input.Kind == "document" {
			if issue, found := issues[input.OwnerKey]; found {
				appendResult(issue)
			}
		}
		appendResult(i)
	}
	copy(page.Results, sorted[:n])
}

// Borrow only from a document on the final page. The original statement's passage ID
// preserves its exact page on fallback or identity; a new order uses its own first document.
func (page *searchPage) showRerankPassages(offset int) {
	var documents map[string]int
	for i, row := range page.Results {
		if row.Kind != "document" || row.Owner.Kind != "issue" {
			continue
		}
		key := row.ID
		if page.reordered {
			key = row.Owner.Key
		}
		if _, exists := documents[key]; !exists {
			if documents == nil {
				documents = make(map[string]int)
			}
			documents[key] = i
		}
	}
	if len(documents) == 0 {
		return
	}
	for i := range page.Results {
		issue := &page.Results[i]
		if issue.Kind != "issue" {
			continue
		}
		key := issue.ID
		if !page.reordered {
			key = page.passageIDs[offset+i]
		}
		if doc, found := documents[key]; found {
			copyRerankPassage(issue, page.Results[doc])
		}
	}
}

func copyRerankPassage(issue *displaymodel.SearchResult, doc displaymodel.SearchResult) {
	issue.Snippet = doc.Snippet
	issue.SnippetTree = doc.SnippetTree
	issue.SnippetTreeTaskComments = doc.SnippetTreeTaskComments
}
