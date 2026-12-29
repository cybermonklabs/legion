package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type searchParameters struct {
	text           string
	project        string
	projects       []string
	numberProject  string
	status         string
	author         string
	since          *time.Time
	until          *time.Time
	kinds          searchKinds
	limit          int
	offset         int
	keywordsOnly   bool
	waitForMeaning bool
	trees          bool
	ownKeys        []string
	stopWordsOnly  bool
	reading        *searchReading
	engine         *searchEngine
	versions       *store.TextVersions
	missingIndexes store.SearchIndexSet
	builtin        bool
	who            model.Actor
	viewer         model.Viewer
	logKey         string
	clock          clock.Clock
}

func (p searchParameters) boundClock() clock.Clock {
	if p.clock == nil {
		return clock.Real()
	}
	return p.clock
}

func (p searchParameters) projectScope() searchProjectScope {
	if len(p.projects) > 0 {
		return searchSeveralProjects
	}
	return searchOneProject
}

func (p searchParameters) namesProjects() bool {
	return p.project != "" || p.projectScope() == searchSeveralProjects
}

func (p searchParameters) projectArgument() any {
	if p.projectScope() == searchSeveralProjects {
		if readable := p.readableProjects(); len(readable) > 0 {
			return readable
		}
		return p.projects
	}
	return p.project
}

func (p searchParameters) readableProjects() []string {
	named := p.projects
	if p.projectScope() == searchOneProject {
		if p.project == "" {
			return nil
		}
		named = []string{p.project}
	}
	if p.viewer.All {
		return named
	}
	return slices.DeleteFunc(slices.Clone(named), func(project string) bool { return !viewerReads(p.viewer, project) })
}

func (p searchParameters) numberScope() string {
	switch {
	case p.projectScope() == searchSeveralProjects:
		return ""
	case p.project != "":
		return p.project
	}
	return p.numberProject
}

func (p searchParameters) filtered() bool {
	return p.status != "" || p.author != "" || p.since != nil || p.until != nil
}

func (p searchParameters) ranksFirstAtACut() bool {
	return !p.filtered() && len(p.queryReading().words) > 0 && !p.stopWordsOnly
}

func (p searchParameters) wordsAloneAtACut() bool {
	return p.versions != nil && !p.kinds.hasMeaningArm()
}

func (p searchParameters) queryReading() searchReading {
	if p.reading != nil {
		return *p.reading
	}
	return readSearchQuery(p.text)
}

type searchReading struct {
	words []string
}

func readSearchQuery(q string) searchReading {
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
				reading.words = append(reading.words, strings.TrimRight(word, "-"))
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
						reading.words = append(reading.words, piece)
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

func (r searchReading) firstTerm() string {
	if len(r.words) == 0 {
		return ""
	}
	return r.words[0]
}

var (
	searchIssueKeyPattern        = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]{1,9})[-\s]+([0-9]{1,9})$`)
	searchCompactIssueKeyPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{2,18}$`)
	searchIssueNumberPattern     = regexp.MustCompile(`^([0-9]{1,9})$`)
	searchIssueKeyInWordPattern  = regexp.MustCompile(`([A-Za-z][A-Za-z0-9]{1,9})-([0-9]{1,9})`)
	searchAuthorPattern          = regexp.MustCompile(`^\S+$`)
)

func searchKeyForms(q string) (keys []string, number int) {
	text := strings.TrimSpace(q)
	if match := searchIssueKeyPattern.FindStringSubmatch(text); match != nil {
		if parsed, _ := strconv.Atoi(match[2]); parsed > 0 {
			return []string{fmt.Sprintf("%s-%d", strings.ToUpper(match[1]), parsed)}, 0
		}
		return nil, 0
	}
	if match := searchIssueNumberPattern.FindStringSubmatch(text); match != nil {
		parsed, _ := strconv.Atoi(match[1])
		return nil, parsed
	}
	if searchCompactIssueKeyPattern.MatchString(text) {
		for split := len(text) - 1; split >= 2 && len(text)-split <= 9; split-- {
			if text[split] < '0' || text[split] > '9' {
				break
			}
			if parsed, _ := strconv.Atoi(text[split:]); split <= 10 && parsed > 0 {
				keys = append(keys, fmt.Sprintf("%s-%d", strings.ToUpper(text[:split]), parsed))
			}
		}
	}
	return keys, 0
}

func searchKeysIn(words []string) []string {
	var keys []string
	continues := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || unicode.Is(unicode.Pc, r)
	}
	for _, word := range words {
		for _, at := range searchIssueKeyInWordPattern.FindAllStringSubmatchIndex(word, -1) {
			before, _ := utf8.DecodeLastRuneInString(word[:at[0]])
			rest := word[at[1]:]
			after, _ := utf8.DecodeRuneInString(rest)
			version := len(rest) > 1 && rest[0] == '.' && rest[1] >= '0' && rest[1] <= '9'
			if at[0] > 0 && continues(before) || rest != "" && continues(after) || version {
				continue
			}
			number, _ := strconv.Atoi(word[at[4]:at[5]])
			if number == 0 {
				continue
			}
			key := fmt.Sprintf("%s-%d", strings.ToUpper(word[at[2]:at[3]]), number)
			if slices.Contains(keys, key) {
				continue
			}
			if keys = append(keys, key); len(keys) == contracts.SearchKindDepth {
				return keys
			}
		}
	}
	return keys
}

func searchOwnIssueKeys(ctx context.Context, q store.Queryer, text, scope string, viewer model.Viewer) ([]string, error) {
	keys, number := searchKeyForms(text)
	if len(keys) != 0 {
		return keys, nil
	}
	if number == 0 {
		return []string{}, nil
	}
	rows, err := q.Query(ctx,
		`select key from issues where number = $1 and ($2 = '' or project_key = $2) and `+
			access.ProjectClause("project_key", "$3")+` order by project_key`,
		number, scope, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (p searchParameters) leadKeys(ctx context.Context, q store.Queryer) ([]string, error) {
	keys, err := searchOwnIssueKeys(ctx, q, p.text, p.numberScope(), p.viewer)
	if err != nil || len(keys) != 0 {
		return keys, err
	}
	return searchKeysIn(p.queryReading().words), nil
}

func searchQueryBase(parameters searchParameters) []any {
	return []any{parameters.text, parameters.projectArgument(), parameters.limit,
		parameters.queryReading().firstTerm(), headlineOptions, parameters.offset,
		contracts.SearchKindDepth, searchFusionK}
}

func searchQOpenerArguments(parameters searchParameters) []any {
	keys := parameters.ownKeys
	if keys == nil {
		keys = []string{}
	}
	arguments := []any{keys, parameters.status, parameters.author, parameters.since}
	if parameters.until != nil {
		arguments = append(arguments, parameters.until)
	}
	return arguments
}

func searchQueryArguments(ctx context.Context, parameters searchParameters) []any {
	arguments := append(searchQueryBase(parameters), searchQOpenerArguments(parameters)...)
	arguments = append(arguments, refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer))
	return appendSearchOrigins(ctx, arguments, parameters.trees)
}

func searchMeaningQueryArguments(ctx context.Context, parameters searchParameters, vector []float32, identity string) []any {
	arguments := append(searchQueryBase(parameters), embed.Literal(vector), searchMeaningFloor, identity)
	arguments = append(arguments, searchQOpenerArguments(parameters)...)
	arguments = append(arguments, refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer))
	return appendSearchOrigins(ctx, arguments, parameters.trees)
}

func searchAppliedFilters(parameters searchParameters) model.SearchFilters {
	filters := model.SearchFilters{Project: parameters.project, Status: parameters.status, Author: parameters.author}
	if parameters.since != nil {
		filters.UpdatedSince = parameters.since.Format(time.RFC3339Nano)
	}
	return filters
}

func parseSearchFilters(w http.ResponseWriter, r *http.Request, query url.Values) (status, author string, since *time.Time, ok bool) {
	if values, present := query["status"]; present {
		status = strings.TrimSpace(values[0])
		if len(values) != 1 || !model.IsIssueStatus(status) {
			refusal := searchStatusRefusal()
			writeError(w, r, refusal.code, refusal.message)
			return "", "", nil, false
		}
	}
	if values, present := query["author"]; present {
		author = strings.TrimSpace(values[0])
		if len(values) != 1 || !searchAuthorTaken(author) {
			refusal := searchAuthorRefusal()
			writeError(w, r, refusal.code, refusal.message)
			return "", "", nil, false
		}
	}
	if values, present := query["updated_since"]; present {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(values[0]))
		if len(values) != 1 || err != nil {
			writeError(w, r, apicode.InvalidUpdatedSince, "updated_since must be an RFC3339 timestamp")
			return "", "", nil, false
		}
		since = &parsed
	}
	return status, author, since, true
}

func searchStatusRefusal() *apiError {
	return errorf(apicode.InvalidStatus, "status must be one of %s", strings.Join(model.IssueStatuses, ", "))
}

func searchAuthorTaken(author string) bool {
	return searchAuthorPattern.MatchString(author) && text.Units16(author) <= searchAuthorMax
}

func searchAuthorRefusal() *apiError {
	return errorf(apicode.InvalidAuthor,
		"author must be one actor id - a person's login or a session id, with no whitespace - of at most %d characters",
		searchAuthorMax)
}
