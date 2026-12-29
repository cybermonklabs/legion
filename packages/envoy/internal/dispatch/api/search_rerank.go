package api

import (
	"context"
	"errors"
	"html"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
)

const (
	searchRerankDepth             = 50
	searchRerankCharacters        = 600
	searchRerankPassageWords      = 6
	searchRerankPassageCharacters = 2000
)

var searchMarkRemover = strings.NewReplacer("<mark>", "", "</mark>", "")

const searchRerankUnavailableLine = "dispatch search: reranking gave no order, keeping the fused order"

var errSearchRerankOrder = errors.New("the answer is not an order of the page's hits")

type SearchReranking struct {
	Client  rerank.Reranker
	Timeout time.Duration
}

type searchPage struct {
	displaymodel.SearchResponse
	inputs     []rerank.Input
	passageIDs []string
	leads      int
	reordered  bool
}

func (p *searchPage) addRerankInput(kind, key, title, document, indexed string) {
	if p.inputs == nil {
		p.inputs = make([]rerank.Input, 0, searchRerankDepth)
	}
	p.inputs = append(p.inputs, rerank.Input{Kind: kind, OwnerKey: key, OwnerTitle: title, DocumentName: document, Text: indexed})
}

func (p *searchPage) addRerankPassages(query string) {
	if len(strings.Fields(query)) < searchRerankPassageWords {
		return
	}
	documents := make(map[string]string)
	for _, row := range p.Results {
		if row.Kind == "document" {
			documents[row.ID] = row.Snippet
		}
	}
	for i := range p.inputs {
		snippet := p.Results[i].Snippet
		if p.Results[i].Kind == "issue" {
			if passage, found := documents[p.passageIDs[i]]; found {
				snippet = passage
			}
		}
		if snippet == "" {
			continue
		}
		passage := []rune(html.UnescapeString(searchMarkRemover.Replace(snippet)))
		if len(passage) > searchRerankPassageCharacters {
			passage = passage[:searchRerankPassageCharacters]
		}
		p.inputs[i].Text += "\nMatched passage: " + string(passage)
	}
}

func skipSearchRerank(ctx context.Context) {
	searchTraceOf(ctx).start(searchStepRerank).end("skipped")
}

func (r SearchReranking) finishPage(ctx context.Context, params searchParameters, page *searchPage) error {
	if len(page.inputs) == 0 || params.offset >= len(page.Results) {
		skipSearchRerank(ctx)
		page.cut(params)
		return nil
	}
	started := time.Now()
	trace := searchTraceOf(ctx)
	step := trace.start(searchStepRerank)
	bound, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	page.addRerankPassages(params.text)
	positions, err := r.Client.Rerank(bound, params.text, page.inputs)
	outcome := "reranked"
	ended := ctx.Err()
	if ended != nil && !errors.Is(ended, context.DeadlineExceeded) {
		step.end(searchOutcomeCanceled)
		return ended
	}
	deadline, _ := bound.Deadline()
	switch {
	case ended != nil, !time.Now().Before(deadline), errors.Is(err, context.DeadlineExceeded):
		outcome = searchOutcomeTimedOut
		if err == nil {
			err = context.DeadlineExceeded
		}
	case err != nil:
		outcome = searchOutcomeFailed
	case !applySearchRerank(page, positions):
		outcome, err = searchOutcomeFailed, errSearchRerankOrder
	}
	if err != nil {
		page.RerankFallback = outcome
		slog.Warn(searchRerankUnavailableLine, "search_id", trace.recordID(), "outcome", outcome, "error", err)
	}
	page.cut(params)
	step.end(outcome)
	page.TookMS += time.Since(started).Milliseconds()
	return nil
}

func (p *searchPage) cut(params searchParameters) {
	start := min(params.offset, len(p.Results))
	end := min(params.offset+params.limit, len(p.Results))
	p.Results = p.Results[start:end]
	p.showRerankPassages(start)
}

func applySearchRerank(page *searchPage, positions []int) bool {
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
			placeSearchRerank(page, order[:n])
			page.reordered = true
			return true
		}
	}
	return true
}

func placeSearchRerank(page *searchPage, order []int) {
	var issues = make(map[string]int)
	for pos, input := range page.inputs {
		if input.Kind == "issue" {
			issues[input.OwnerKey] = pos
		}
	}
	var placed [searchRerankDepth]bool
	var sorted [searchRerankDepth]displaymodel.SearchResult
	n := 0
	place := func(pos int) {
		if !placed[pos] {
			sorted[n] = page.Results[pos]
			placed[pos] = true
			n++
		}
	}
	for pos := range page.leads {
		place(pos)
	}
	for _, pos := range order {
		input := page.inputs[pos]
		if input.Kind == "document" {
			if issue, found := issues[input.OwnerKey]; found {
				place(issue)
			}
		}
		place(pos)
	}
	copy(page.Results, sorted[:n])
}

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
