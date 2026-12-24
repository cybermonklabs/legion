package search

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type SearchParameters struct {
	Text           string
	Project        string
	Projects       []string
	NumberProject  string
	Status         string
	Author         string
	Since          *time.Time
	Until          *time.Time
	Kinds          SearchKinds
	Limit          int
	Offset         int
	KeywordsOnly   bool
	WaitForMeaning bool
	Trees          bool
	OwnKeys        []string
	StopWordsOnly  bool
	Reading        *searchReading
	Engine         *SearchEngine
	Versions       *store.TextVersions
	MissingIndexes store.SearchIndexSet
	Who            model.Actor
	Viewer         model.Viewer
	LogKey         string
	Clock          clock.Clock
}

func (p SearchParameters) BoundClock() clock.Clock {
	if p.Clock == nil {
		return clock.Real()
	}
	return p.Clock
}

func (p SearchParameters) ProjectScope() SearchProjectScope {
	if len(p.Projects) > 0 {
		return SearchSeveralProjects
	}
	return SearchOneProject
}

func (p SearchParameters) NamesProjects() bool {
	return p.Project != "" || p.ProjectScope() == SearchSeveralProjects
}

func (p SearchParameters) ProjectArgument() any {
	if p.ProjectScope() == SearchSeveralProjects {
		if readable := p.ReadableProjects(); len(readable) > 0 {
			return readable
		}
		return p.Projects
	}
	return p.Project
}

func (p SearchParameters) ReadableProjects() []string {
	named := p.Projects
	if p.ProjectScope() == SearchOneProject {
		if p.Project == "" {
			return nil
		}
		named = []string{p.Project}
	}
	if p.Viewer.All {
		return named
	}
	return slices.DeleteFunc(slices.Clone(named), func(project string) bool { return !access.ViewerReads(p.Viewer, project) })
}

func (p SearchParameters) NumberScope() string {
	switch {
	case p.ProjectScope() == SearchSeveralProjects:
		return ""
	case p.Project != "":
		return p.Project
	}
	return p.NumberProject
}

func (p SearchParameters) Filtered() bool {
	return p.Status != "" || p.Author != "" || p.Since != nil || p.Until != nil
}

func (p SearchParameters) RanksFirstAtACut() bool {
	return !p.Filtered() && len(p.QueryReading().Words) > 0 && !p.StopWordsOnly
}

func (p SearchParameters) WordsAloneAtACut() bool {
	return p.Versions != nil && !p.Kinds.HasMeaningArm()
}

func (p SearchParameters) QueryReading() searchReading {
	if p.Reading != nil {
		return *p.Reading
	}
	return ReadSearchQuery(p.Text)
}

type searchReading struct {
	Words []string
}

func ReadSearchQuery(q string) searchReading {
	var reading searchReading
	isBreak := func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`!&|()<`, r) }
	dashes := 0
	readTerm := func(term string) {
		switch {
		case strings.EqualFold(term, "or"):
			dashes = 0
		case !searchHasWordRune(term):
			dashes += strings.Count(term, "-")
		default:
			word := strings.TrimLeft(term, "-")
			dashes += len(term) - len(word)
			if dashes%2 == 0 {
				reading.Words = append(reading.Words, strings.TrimRight(word, "-"))
			}
			dashes = 0
		}
	}
	for rest := q; rest != ""; {
		end := strings.IndexFunc(rest, func(r rune) bool { return r == '"' || isBreak(r) })
		switch {
		case end < 0:
			readTerm(rest)
			rest = ""
		case rest[end] != '"':
			readTerm(rest[:end])
			rest = strings.TrimLeftFunc(rest[end:], isBreak)
		default:
			readTerm(rest[:end])
			var body string
			body, rest, _ = strings.Cut(rest[end+1:], `"`)
			if dashes%2 == 0 {
				for _, piece := range strings.FieldsFunc(body, isBreak) {
					if piece = strings.Trim(piece, "-"); searchHasWordRune(piece) {
						reading.Words = append(reading.Words, piece)
					}
				}
			}
			dashes = 0
		}
	}
	return reading
}

func searchHasWordRune(value string) bool {
	return strings.ContainsFunc(value, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

func (r searchReading) FirstTerm() string {
	if len(r.Words) == 0 {
		return ""
	}
	return r.Words[0]
}

func searchQueryBase(parameters SearchParameters) []any {
	return []any{parameters.Text, parameters.ProjectArgument(), parameters.Limit,
		parameters.QueryReading().FirstTerm(), HeadlineOptions, parameters.Offset,
		contracts.SearchKindDepth, SearchFusionK}
}

func searchQOpenerArguments(parameters SearchParameters) []any {
	keys := parameters.OwnKeys
	if keys == nil {
		keys = []string{}
	}
	arguments := []any{keys, parameters.Status, parameters.Author, parameters.Since}
	if parameters.Until != nil {
		arguments = append(arguments, parameters.Until)
	}
	return arguments
}

func SearchQueryArguments(ctx context.Context, parameters SearchParameters) []any {
	arguments := append(searchQueryBase(parameters), searchQOpenerArguments(parameters)...)
	arguments = append(arguments, refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer))
	return AppendSearchOrigins(ctx, arguments, parameters.Trees)
}

func SearchMeaningQueryArguments(ctx context.Context, parameters SearchParameters, vector []float32, identity string) []any {
	arguments := append(searchQueryBase(parameters), embed.Literal(vector), SearchMeaningFloor, identity)
	arguments = append(arguments, searchQOpenerArguments(parameters)...)
	arguments = append(arguments, refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer))
	return AppendSearchOrigins(ctx, arguments, parameters.Trees)
}
