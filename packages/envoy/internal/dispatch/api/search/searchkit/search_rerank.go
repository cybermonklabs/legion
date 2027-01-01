package searchkit

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/azurefoundry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rerank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	SearchRerankDepth      = 50
	SearchRerankCharacters = 600
)

const searchRerankUnavailableLine = "dispatch search: reranking gave no order, keeping the fused order"

var errSearchRerankOrder = errors.New("the answer is not an order of the page's hits")

const RerankerHeader = "Dispatch-Reranker"

type searchPage struct {
	displaymodel.SearchResponse
	inputs     []rerank.Input
	passageIDs []string
	leads      int
	reordered  bool
	keysAlone  bool
}

func (p *searchPage) addRerankInput(kind, key, title, document, indexed string) {
	if p.inputs == nil {
		p.inputs = make([]rerank.Input, 0, SearchRerankDepth)
	}
	p.inputs = append(p.inputs, rerank.Input{Kind: kind, OwnerKey: key, OwnerTitle: title, DocumentName: document, Text: indexed})
}

func (p *searchPage) excerptRerankInputs(ctx context.Context, query string) error {
	terms := rerankTerms(query)
	for i := range p.inputs {
		if err := ctx.Err(); err != nil {
			return err
		}
		passages := rerankPassages(p.inputs[i].Text)
		p.inputs[i].Text = rerankOpening(passages)
		if best := bestRerankPassage(terms, passages); best > 0 {
			p.inputs[i].Passage = passages[best]
		} else if len(passages[0]) > len(p.inputs[i].Text) {
			p.inputs[i].Text = passages[0]
		}
	}
	return ctx.Err()
}

func skipSearchRerank(ctx context.Context) {
	SearchTraceOf(ctx).start(searchStepRerank).end("skipped")
}

func finishRerankPage(ctx context.Context, r core.SearchReranking, params SearchParameters, page *searchPage) error {
	if len(page.inputs) == 0 || params.Offset >= len(page.Results) {
		skipSearchRerank(ctx)
		page.cut(params)
		return nil
	}
	started := time.Now()
	trace := SearchTraceOf(ctx)
	step := trace.start(searchStepRerank)
	bound, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	var positions []int
	err := page.excerptRerankInputs(bound, params.Text)
	if err == nil {
		positions, err = r.Client.Rerank(bound, params.Text, page.inputs)
	}
	outcome := "reranked"
	ended := ctx.Err()
	if ended != nil && !errors.Is(ended, context.DeadlineExceeded) {
		step.end(SearchOutcomeCanceled)
		return ended
	}
	deadline, _ := bound.Deadline()
	switch {
	case ended != nil, !time.Now().Before(deadline), errors.Is(err, context.DeadlineExceeded):
		outcome = core.SearchOutcomeTimedOut
		if err == nil {
			err = context.DeadlineExceeded
		}
	case err != nil:
		outcome = SearchOutcomeFailed
	case !applySearchRerank(page, positions):
		outcome, err = SearchOutcomeFailed, errSearchRerankOrder
	}
	if err != nil {
		page.RerankFallback = outcome
		slog.Warn(searchRerankUnavailableLine, searchRerankFailure(trace.RecordID(), outcome, err)...)
	}
	page.cut(params)
	step.end(outcome)
	page.TookMS += time.Since(started).Milliseconds()
	return nil
}

func (p searchPage) holdsCallersPage(params SearchParameters) bool {
	if params.rerank {
		return len(p.Results) > params.Offset
	}
	return len(p.Results) > 0
}

func searchEveryKeyReadable(projects, viewer string) string {
	return `not exists (select from unnest(` + projects + `::text[]) k
	where not exists (select from projects p where p.key = k and ` + access.ProjectClause("p.key", viewer) + `))`
}

var searchKeysAloneReadableSQL = `select ` + searchEveryKeyReadable("$1", "$2")

func (p SearchParameters) keysAloneReadable(ctx context.Context, q store.Queryer) (bool, error) {
	projects := searchKeyProjectsAlone(p.Text)
	if !p.rerank || len(projects) == 0 {
		return false, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	var readable bool
	err := q.QueryRow(ctx, searchKeysAloneReadableSQL, projects, access.VisibilityArgument(p.Viewer)).Scan(&readable)
	return readable, err
}

func (p *searchPage) cut(params SearchParameters) {
	start := min(params.Offset, len(p.Results))
	end := min(params.Offset+params.Limit, len(p.Results))
	p.Results = p.Results[start:end]
	p.showRerankPassages(start)
}

func applySearchRerank(page *searchPage, positions []int) bool {
	n := len(page.inputs)
	var present [SearchRerankDepth]bool
	var order [SearchRerankDepth]int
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
	var placed [SearchRerankDepth]bool
	var sorted [SearchRerankDepth]displaymodel.SearchResult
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

func searchRerankFailure(search, outcome string, err error) []any {
	reason, status := SearchOutcomeFailed, 0
	var failed *azurefoundry.Error
	switch {
	case outcome == core.SearchOutcomeTimedOut:
		reason = outcome
	case errors.Is(err, errSearchRerankOrder):
		reason = "bad_order"
	case errors.As(err, &failed):
		reason, status = string(failed.Kind), failed.Status
	}
	attributes := []any{"search_id", search, "outcome", outcome, "reason", reason}
	if status != 0 {
		attributes = append(attributes, "http_status", status)
	}
	return attributes
}
