package search

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	SearchStepIndexes         = "search_indexes"
	SearchStepKeys            = "keys"
	SearchStepNumnode         = "numnode"
	SearchStepMeaningSlot     = "meaning_slot"
	SearchStepEmbed           = "embed"
	SearchStepBM25Read        = "bm25_read"
	SearchStepStatement       = "statement"
	SearchStepKeywordFallback = "keyword_fallback"
	SearchStepPostMarks       = "post_marks"
	SearchStepAsksAtCut       = "asks_at_cut"
	SearchStepDisplay         = "display"
)

const (
	SearchOutcomeOK       = "ok"
	SearchOutcomeFailed   = "failed"
	SearchOutcomeTimedOut = "timed_out"
	SearchOutcomeCanceled = "canceled"
)

const (
	SearchFallbackNoEmbedder     = "no_embedder"
	SearchFallbackEmbedTimeout   = "embed_timeout"
	SearchFallbackEmbedCancelled = "embed_cancelled"
	SearchFallbackEmbedFailed    = "embed_failed"
	SearchFallbackMeaningTimeout = contracts.SearchDegradedMeaningTimeout
)

const searchRecordProjectKeys = 10

func searchRecordFiltersOf(parameters SearchParameters) SearchRecordFilters {
	filters := SearchRecordFilters{NumberProject: parameters.NumberProject, Status: parameters.Status, Author: parameters.Author}
	switch {
	case len(parameters.Projects) > 0:
		filters.Projects = parameters.Projects[:min(len(parameters.Projects), searchRecordProjectKeys)]
		filters.ProjectCount = len(parameters.Projects)
	case parameters.Project != "":
		filters.Projects, filters.ProjectCount = []string{parameters.Project}, 1
	}
	if parameters.Since != nil {
		filters.Since = parameters.Since.UTC().Format(time.RFC3339Nano)
	}
	if parameters.Until != nil {
		filters.Until = parameters.Until.UTC().Format(time.RFC3339Nano)
	}
	filters.Kinds = parameters.Kinds.Ranked()
	if parameters.Versions != nil {
		filters.AsOf = parameters.Versions.Cut.UTC().Format(time.RFC3339Nano)
	}
	return filters
}

type SearchTrace struct {
	Id           string
	Started      time.Time
	Origin       searchorigin.Origin
	Words        string
	WordsCut     bool
	Filters      SearchRecordFilters
	KeywordsOnly bool
	Limit        int
	Offset       int
	Steps        []SearchStep
	Statement    SearchStepClock
	Shape        string
	Fallback     string
	Embedder     string
	TextVersion  int
	EmbedUS      *int64
	ResultKinds  []string
	ResultIDs    []string
	Total        *int
	Broadened    bool
	Status       string
	TotalUS      int64
	HttpStatus   *int
}

type SearchTraceKey struct{}

func SearchTraceOf(ctx context.Context) *SearchTrace {
	trace, _ := ctx.Value(SearchTraceKey{}).(*SearchTrace)
	return trace
}

func (t *SearchTrace) RecordID() string {
	if t == nil {
		return ""
	}
	return t.Id
}

func (t *SearchTrace) Take(origin searchorigin.Origin, parameters SearchParameters) {
	if t == nil {
		return
	}
	t.Origin = origin
	t.Words, t.WordsCut = searchRecordWords(parameters.Text)
	t.Filters = searchRecordFiltersOf(parameters)
	t.KeywordsOnly, t.Limit, t.Offset = parameters.KeywordsOnly, parameters.Limit, parameters.Offset
}

func searchRecordWords(written string) (words string, cut bool) {
	return text.HeadUnits16(pmdoc.LineFeeds(text.StorableReplacement(written)), contracts.SearchQueryMax)
}

type SearchStepClock struct {
	trace   *SearchTrace
	Name    string
	Started time.Time
}

func (t *SearchTrace) Start(name string) SearchStepClock {
	return SearchStepClock{trace: t, Name: name, Started: time.Now()}
}

func (c SearchStepClock) End(outcome string) int64 {
	us := time.Since(c.Started).Microseconds()
	if c.trace != nil {
		c.trace.Steps = append(c.trace.Steps, SearchStep{Name: c.Name, US: us, Outcome: outcome})
	}
	return us
}

func (c SearchStepClock) EndWith(ctx context.Context, err error) {
	c.End(searchOutcome(ctx, err))
}

func (t *SearchTrace) StartStatement(name string) {
	if t != nil {
		t.Statement = t.Start(name)
	}
}

func (t *SearchTrace) StartBM25() SearchStepClock {
	if t == nil || t.Statement.trace == nil {
		return SearchStepClock{}
	}
	return t.Start(SearchStepBM25Read)
}

func (c SearchStepClock) FinishBM25(ctx context.Context, err error, path string) {
	if c.trace == nil {
		return
	}
	us := c.End(searchOutcome(ctx, err))
	c.trace.Steps[len(c.trace.Steps)-1].Path = path
	if err != nil {
		c.trace.Statement = SearchStepClock{}
		return
	}
	c.trace.OutsideStatement(us)
}

func (t *SearchTrace) OutsideStatement(us int64) {
	if t != nil && t.Statement.trace != nil {
		t.Statement.Started = t.Statement.Started.Add(time.Duration(us) * time.Microsecond)
	}
}

func (t *SearchTrace) EndStatement(ctx context.Context, err error) {
	if t != nil && t.Statement.trace != nil {
		t.Statement.EndWith(ctx, err)
		t.Statement = SearchStepClock{}
	}
}

func (t *SearchTrace) HandOffStatement(outcome, next string) SearchStepClock {
	if t != nil && t.Statement.trace != nil {
		t.Statement.End(outcome)
		t.Statement = SearchStepClock{}
	}
	return t.Start(next)
}

func (c SearchStepClock) EndEmbedding(reason string) {
	c.trace.NoteEmbedding(c.End(embeddingOutcome(reason)), reason)
}

func (t *SearchTrace) NoteEmbedding(us int64, reason string) {
	if t != nil {
		t.EmbedUS, t.Fallback = &us, reason
	}
}

func embeddingOutcome(reason string) string {
	switch reason {
	case SearchFallbackEmbedCancelled:
		return SearchOutcomeCanceled
	case SearchFallbackEmbedTimeout:
		return SearchOutcomeTimedOut
	case SearchFallbackEmbedFailed:
		return SearchOutcomeFailed
	}
	return SearchOutcomeOK
}

func (t *SearchTrace) ReserveEmbedding() int {
	if t == nil {
		return -1
	}
	t.Steps = append(t.Steps, SearchStep{Name: SearchStepEmbed})
	return len(t.Steps) - 1
}

func (t *SearchTrace) FillEmbedding(at int, us int64, reason string) {
	if t == nil || at < 0 {
		return
	}
	t.Steps[at] = SearchStep{Name: SearchStepEmbed, US: us, Outcome: embeddingOutcome(reason)}
}

func (t *SearchTrace) NoteShape(shape string) {
	if t != nil {
		t.Shape = shape
	}
}

func (t *SearchTrace) NoteNoEmbedder() {
	if t != nil {
		t.Fallback = SearchFallbackNoEmbedder
	}
}

func (t *SearchTrace) NoteVectorSet(identity string) {
	if t != nil {
		t.Embedder, t.TextVersion = identity, refs.EmbeddedTextVersion
	}
}

func (t *SearchTrace) NoteMeaningTimeout() {
	if t != nil {
		t.Fallback, t.Embedder, t.TextVersion = SearchFallbackMeaningTimeout, "", 0
	}
}

func (t *SearchTrace) Settle(ctx context.Context, response displaymodel.SearchResponse, err error) {
	if t == nil {
		return
	}
	t.Status = searchOutcome(ctx, err)
	if err == nil {
		total := response.Total
		t.Total, t.Broadened = &total, response.Query.Broadened
		t.ResultKinds, t.ResultIDs = make([]string, len(response.Results)), make([]string, len(response.Results))
		for index, result := range response.Results {
			t.ResultKinds[index], t.ResultIDs[index] = result.Kind, result.ID
		}
	}
}

func (t *SearchTrace) Fail(ctx context.Context, err error) {
	if t != nil {
		t.Status = searchOutcome(ctx, err)
	}
}

func searchOutcome(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return SearchOutcomeOK
	case errors.Is(err, ErrSearchTimedOut):
		return SearchOutcomeTimedOut
	case ctx.Err() != nil:
		return SearchOutcomeCanceled
	default:
		return SearchOutcomeFailed
	}
}
