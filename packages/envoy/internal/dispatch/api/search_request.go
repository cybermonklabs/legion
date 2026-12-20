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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchParameters is one validated search: the words, the filters every leg of it is narrowed
// by, the project a bare issue number is read in, and the page. project is the one project the
// search is narrowed to, empty for every project; projects is set in its place, with project
// empty, where a request names several (two or more),
// and the statements then take their several-project form (searchProjectScope).
// numberProject is the project the page a person searched from names, which narrows nothing at
// all (numberScope). since and until are the window the date filter keeps, [since, until), each
// nil for no bound: /api/v1 names since alone. ownKeys is what runSearch resolves the words to
// when they name an issue (searchOwnIssueKeys) and empty otherwise. stopWordsOnly is whether
// runSearch found that no plain word of the query gives PostgreSQL a lexeme, every one of them a
// stop word (ranksFirstAtACut); runSearch reads it only for a search at a cut, and it is false
// wherever runSearch did not read it (a search of the present, a query that names an issue by
// key, the answerer's own search and the package's tests), and the words alone then choose.
// keywordsOnly is the request's own ?keywords_only=true: the search runs the
// keyword statement and makes no embedding call, whatever embedder the deployment configured
// (runSearch). trees is whether the caller reads display trees (wantsDisplayTrees), which each
// hit's snippet is cut and marked into beside its text (scanSearchRows), and which every statement
// binds (appendSearchOrigins) so that only a search drawing trees selects the texts its snippets
// were cut from; the answerer's own search reads a hit's title and href alone and asks for none.
//
// who is the credential the search acts for as the record of a write stores it
// (model.Actor.Recorded), which every statement binds after its own values
// (searchQueryArguments) so that no read answers a node reserved for an author who is not that
// credential's (refs.VisibilityArg). The zero actor proves no author. viewer is what the live
// caller may read now (access.Resolve over the request's credential, which who no longer
// carries): every statement binds it after who (access.VisibilityArgument), as q's viewer, and
// every arm holds its rows to the projects it sees before any candidate limit, count or rank
// (searchReadable). A search at a cut reads it as it stands now too. Its zero value is not a
// resolved viewer, so each search entry point refuses it (requireSearchViewer) rather than silently
// returning no project results.
//
// reading is text read as the words a person wrote and the operators around them
// (readSearchQuery), taken once by whoever builds the parameters and handed to every reader of
// it through queryReading.
//
// versions is the keyword table at the cut of a search at a past time (store.TextVersionsAt), and
// nil for a search of the present: the search then runs the statements at the cut
// (searchAsOfQuery, searchAsOfMeaningQuery).
//
// logKey is the keyed hash of the request (searchRequestKey), which the search names on its
// request line beside the shape of each statement it chooses (noteShape). The search route sets
// it; the answerer's own search leaves it empty and names nothing, since the context it runs on
// is another request's, whose line is not this search's.
type searchParameters struct {
	text          string
	project       string
	projects      []string
	numberProject string
	status        string
	author        string
	since         *time.Time
	until         *time.Time
	// kinds are the kinds this search leaves out of the ranking, the count and the page
	// (searchKinds), so its zero value searches every kind the index holds.
	kinds        searchKinds
	limit        int
	offset       int
	keywordsOnly bool
	// Only the asynchronous answerer may wait within its existing deadline.
	waitForMeaning bool
	trees          bool
	ownKeys        []string
	stopWordsOnly  bool
	reading        *searchReading
	// engine is Postgres's reading of the text (readSearchEngine), read by searchAnswer or runSearch
	// and reused by the BM25 read.
	engine   *searchEngine
	versions *store.TextVersions
	// missingIndexes is the set of search indexes a search of the present reads that are not built
	// (server.searchIndexesMissing), which its statements read around (searchParameters.statements);
	// its zero value, every index built, is the search of a server whose indexes are built and of
	// a search at a past time, which reads none of them.
	missingIndexes store.SearchIndexSet
	who            model.Actor
	viewer         model.Viewer
	logKey         string
}

// projectScope is the form of the statements this search runs: several where it names a list of
// projects, and one project, or every project, otherwise.
func (p searchParameters) projectScope() searchProjectScope {
	if len(p.projects) > 0 {
		return searchSeveralProjects
	}
	return searchOneProject
}

// namesProjects is whether the search names a project or several, rather than every project.
func (p searchParameters) namesProjects() bool {
	return p.project != "" || p.projectScope() == searchSeveralProjects
}

// projectArgument is what $2 binds: the list of projects a search of several names, and
// otherwise the one project, empty for every project. A list is cut to the projects the caller may
// read (readableProjects), where any of them is one: a project the caller may not read answers no
// row of any arm (the arms' own access tests), so its rows are not read at all - a walk the
// readable projects alone fill does not come back short and sort them all again. A list naming no
// project the caller may read is kept as it is, and the arms answer nothing.
func (p searchParameters) projectArgument() any {
	if p.projectScope() == searchSeveralProjects {
		if readable := p.readableProjects(); len(readable) > 0 {
			return readable
		}
		return p.projects
	}
	return p.project
}

// readableProjects is the projects the search names that its caller may read (viewerReads): the
// list a search of several names, or the one project, cut to those. It is empty for a search of
// every project, and where the caller may read none of the projects the search names. The server's
// viewer reads every project, so its list is the named one, uncopied; no caller changes it.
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

// numberScope is the project a bare issue number names: the project filter when the request
// narrows by one, since an issue that filter leaves out cannot be on the page whatever context a
// request carries, and otherwise the project of the page the search was made from
// (number_project). Empty for a request naming neither, and then a bare number names the issue of
// that number in every project (searchOwnIssueKeys). Empty too for a request naming several
// projects: the number names its issue in every project, and the legs keep those of the projects
// named, so it names that number's issue of each of them.
func (p searchParameters) numberScope() string {
	switch {
	case p.projectScope() == searchSeveralProjects:
		return ""
	case p.project != "":
		return p.project
	}
	return p.numberProject
}

// filtered is whether this search narrows by any of the three filters every leg carries
// (searchRowFilters): the issue status a row belongs to, the actor that wrote the item it
// names, and when that item was written. The meaning read path asks, because only one of its
// three statements applies those filters inside the comment arm's candidate limit, and a
// search that narrows by one of them has to run that statement whatever project it names
// (meaningStatementFor). The project is no filter of this kind: it is what the three
// statements differ over, and each of them carries it.
func (p searchParameters) filtered() bool {
	return p.status != "" || p.author != "" || p.since != nil || p.until != nil
}

// ranksFirstAtACut reports whether a search at a cut ranks each post kind on its rank before it
// reads a post's row and its issue at the cut (searchAsOfBoundedPosts): only when no filter reads
// a column at the cut (filtered), and only when the query has a word to rank by. A word to rank
// by is a plain word of the query (searchReading.words) that gives PostgreSQL a lexeme, which a
// stop word does not: websearch_to_tsquery drops it, so `the -draft` is !'draft'. runSearch reads
// whether any plain word gives one in the round trip it already makes (stopWordsOnly). A query
// with no word to rank by, of excluded words alone or of stop words beside them, ranks every
// match 0, so every row ties at the boundary and the bound only adds its own reads: on a copy of
// production's event log, a query of excluded words alone at its newest event took 56 s ranked
// first and 21 s read whole. Both paths answer the same; only the cost differs.
func (p searchParameters) ranksFirstAtACut() bool {
	return !p.filtered() && len(p.queryReading().words) > 0 && !p.stopWordsOnly
}

// wordsAloneAtACut reports whether a search is at a cut and every kind it ranks keeps no meaning
// arm there: documents, comments or both (searchKinds.hasMeaningArm). Such a search answers by
// its keyword statement at the cut with no meaning slot, no embedding call and no degraded marker
// (runSearch), and unless it asked for keywords alone that statement inlines its query
// (runKeywordSearch).
func (p searchParameters) wordsAloneAtACut() bool {
	return p.versions != nil && !p.kinds.hasMeaningArm()
}

// queryReading is this search's text read as its words (searchReading), which the search route
// reads once for the whole request (the search handler sets reading from the text it has just
// validated) and every later reader of it takes from here. What the query matches is Postgres's
// own reading (readSearchEngine), not this one. A searchParameters built without one - the
// answerer's own search (goingSearch), and the package's tests - is read here instead, so the one
// reading is a saving rather than something every caller must remember to take.
func (p searchParameters) queryReading() searchReading {
	if p.reading != nil {
		return *p.reading
	}
	return readSearchQuery(p.text)
}

// searchReading is a query's words: the plain words websearch_to_tsquery reads as positive, in
// the query's order, and none it negates. It is no reading of what the query matches: what a
// search of the present matches, the words it ranks by and the operators the answer names are
// Postgres's own reading of the query (searchEngineReadingSQL).
type searchReading struct {
	words []string
}

// searchTermBreaks are the characters beside whitespace that websearch_to_tsquery reads as a
// break between terms, tsquery's own operator characters: a dash after one negates the next
// term, as after a space (`alpha(-beta)` and `x|-y` exclude beta and y), where after other
// punctuation (`x,-y`) it does not.
const searchTermBreaks = `!&|()<`

// readSearchQuery reads q as searchReading describes, in one pass over its characters. It
// follows websearch_to_tsquery's operators and quotes, not every rule of its punctuation, and
// TestReadSearchQueryKeepsNoWordTheQueryExcludes holds each of its rules beside Postgres's own
// reading of the same query. Every reader of a query's words takes them from here, since each
// wants only the words the person did not exclude: a reading that kept `brown` of
// `-"quick brown"` sent that query, which ranks by nothing, down a cut's ranked-first path
// (ranksFirstAtACut), and opened its snippet on the excluded word.
//
// Outside a phrase, whitespace, a searchTermBreaks character and a quote end a term. A dash
// negates the next term that holds a word, or the next phrase: every dash of a term holding no
// letter or digit, and each leading dash of a term that holds one, flips it, so an odd count
// negates and an even one does not (`- beta` and `-beta` exclude beta; `-- beta` reads it as a
// word, as websearch_to_tsquery's !!'beta' matches beta). A term holding no letter or digit is
// no word, so a stray dash never becomes one, and a term's trailing dashes are no part of its
// word. A bare `or` in any case is no word: websearch_to_tsquery reads it as OR between two
// terms, and elsewhere as the word or, which the english configuration drops as a stop word; a
// dash before it is spent on it (`- or beta` is !'or' & 'beta').
//
// A quote opens a phrase, which runs to the next quote or to the end of the query; the text
// before the quote is a term of its own and the text after the closing quote starts a new one, so
// `alpha"beta gamma"` is the word alpha and a phrase. Inside a phrase a dash and `or` are no
// operators: each piece between breaks, its dashes at either end dropped, is a word of the phrase
// (`"red -ferry"` is red ferry). A negated phrase gives no word, so `-"two words" x` reads [x].
func readSearchQuery(q string) searchReading {
	var reading searchReading
	isBreak := func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(searchTermBreaks, r) }
	// dashes is how many dashes wait for the next term that holds a word, or the next phrase.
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
	readPhrase := func(body string) {
		negated := dashes%2 == 1
		dashes = 0
		if negated {
			return
		}
		for _, piece := range strings.FieldsFunc(body, isBreak) {
			if piece = strings.Trim(piece, "-"); searchHasWordRune(piece) {
				reading.words = append(reading.words, piece)
			}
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
			readPhrase(body)
		}
	}
	return reading
}

func searchHasWordRune(value string) bool {
	return strings.ContainsFunc(value, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

// firstTerm is the word the snippet window opens on ($4, searchQueryArguments): the first word of
// the query (searchReading). Empty for a query of no word at all, which is what a snippet of the
// whole text takes.
func (r searchReading) firstTerm() string {
	if len(r.words) == 0 {
		return ""
	}
	return r.words[0]
}

var (
	// searchIssueKeyPattern is an issue key as a person writes it in the bar: the key itself
	// (INFRA-1042), the same in any case (infra-1042), or the key with a space where the hyphen
	// is (INFRA 1042), which is what a person typing fast writes.
	searchIssueKeyPattern        = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]{1,9})[-\s]+([0-9]{1,9})$`)
	searchCompactIssueKeyPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{2,18}$`)
	// searchIssueNumberPattern is an issue number alone (1042), which names the issue of that
	// number in the project the request reads it in (numberScope), or in every project at once.
	searchIssueNumberPattern = regexp.MustCompile(`^([0-9]{1,9})$`)
	// searchIssueKeyInWordPattern is an issue key wherever it stands in a plain word of a longer
	// query (searchKeysIn): alone (INFRA-1042), in any case (infra-1042), inside punctuation
	// (INFRA-1042's, "(INFRA-1042)") or inside a link (dispatch://INFRA-1042/spec). Only the
	// hyphen form is a key there. Beside other words, a word and a number with a space between
	// them, or a number alone, is far more often a version, a count or a date than an issue -
	// `linux 5 kernel`, `deploy 3 now` - and reading it as one would put an issue of that number
	// above every row the words match. The project part has a project key's shape
	// (contracts.ProjectKeyPattern) in any case. A match that runs on into a letter, a digit, a
	// mark or a connector on either side is part of a longer word, which searchKeysIn leaves out
	// (`infra-12abc`, `snake_INFRA-12`, `éINFRA-1`).
	searchIssueKeyInWordPattern = regexp.MustCompile(`([A-Za-z][A-Za-z0-9]{1,9})-([0-9]{1,9})`)
	// searchAuthorPattern is the shape of the author filter's value: one actor id, which holds no
	// whitespace and is never blank.
	searchAuthorPattern = regexp.MustCompile(`^\S+$`)
)

// searchKeyForms reads the whole query as one key, compact key candidates, or a bare issue
// number. The keyword issue arm resolves the candidates by primary key, and the keys a longer
// query holds are searchKeysIn's to read. A key's number is above zero, since a project numbers
// its issues from 1 (text.IssueKeyShape), so CORE-0 and CORE0 name nothing.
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

// searchKeysIn is the keys words hold, read inside each word wherever a key stands in it
// (searchIssueKeyInWordPattern) and spelled as searchKeyForms spells a key - the project upper
// case, the number without its leading zeros, so infra-012 is INFRA-12, and above zero - in the
// order the words name them, each once: that order is the order a search of the present lists
// them in (searchBM25FusedSQL), and a key written twice is still one issue. It reads no table,
// for the reason searchKeyForms reads none: the issue arm matches the keys against issues'
// primary key, so a word that only looks like a key, such as gpt-4 or utf-8, matches no issue and
// leads nothing.
//
// The pattern holds no word boundary of its own: a match that runs on into a letter, a digit, a
// mark or a connector of any script is part of a longer word (éAA-1, AA-1é, aa-1_x), which
// Postgres reads whole, and names nothing. So is one followed by a dot and a digit: `zlib-1.3.1`
// and `linux-6.8` are versions, not ZLIB-1 and LINUX-6, while a dot before anything else ends the
// key (`INFRA-1042.md`, `see INFRA-1042.`). The keys are the first contracts.SearchKindDepth a
// query writes: the issue arm keeps that many of each list before the page places them by their
// order, so a later key could only take an earlier one's place.
//
// Atoi cannot fail, as in searchKeyForms: the pattern matches at most nine digits.
func searchKeysIn(words []string) []string {
	keys := []string{}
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
			key := fmt.Sprintf("%s-%d", strings.ToUpper(word[at[2]:at[3]]), number)
			if number == 0 || slices.Contains(keys, key) {
				continue
			}
			if keys = append(keys, key); len(keys) == contracts.SearchKindDepth {
				return keys
			}
		}
	}
	return keys
}

// searchOwnIssueKeys is the issues the query names by key, each of which leads the page
// (searchOwnKeyLead), in the order a search of the present lists them (searchBM25FusedSQL). A
// query that is wholly one key, one word that may be a key without its hyphen, or one number is
// read as that first (searchKeyForms). A key form names its candidate keys and needs no read of
// its own: the issue arm matches the keys it is given, and matches nothing when no issue holds
// one. A number alone names the issue of that number in each project, which only this one read
// can answer, and only a query that is a bare number ever pays for it; numberScope is the project
// it is read in, which names that project's issue alone, and without one every matching issue, in
// project order.
//
// Any other query names each key its plain words hold (searchKeysIn), wherever it stands among
// them, so `SRCH-12 follow-up`, or a link a person pasted, answers the issue it names first and
// the rows its words match after it, however much more often another item writes the key and
// those words. The words are the query's reading (searchReading.words) and not its text, so a key
// inside an excluded term, `-SRCH-12 retry` or `-"two SRCH-12"`, names nothing: the person asked
// to leave it out.
//
// The second answer says whether runSearch must read the query's words before it runs a
// statement (the numnode check, and at a cut the lexeme read). Only a query that is wholly a key
// form naming an issue answers that issue whatever its words read as; a longer query's keys are
// words of it like any other, so they spare it no reading of its words.
func (s *server) searchOwnIssueKeys(ctx context.Context, parameters searchParameters) ([]string, bool, error) {
	keys, number := searchKeyForms(parameters.text)
	switch {
	case len(keys) != 0:
		return keys, false, nil
	case number != 0:
		rows, err := s.deps.Store.Pool.Query(ctx,
			`select key from issues where number = $1 and ($2 = '' or project_key = $2) order by project_key`, number, parameters.numberScope())
		if err != nil {
			return nil, false, err
		}
		// CollectRows answers a non-nil slice when there are no rows, which is what the
		// statement's $11::text[] needs: '{}' rather than NULL.
		named, err := pgx.CollectRows(rows, pgx.RowTo[string])
		return named, len(named) == 0, err
	}
	return searchKeysIn(parameters.queryReading().words), true, nil
}

// searchQueryBase is the eight parameters both of search's statements open with, in the order
// searchQueryBody's own comment names them: the query, the project (projectArgument), the page and
// the two constants. The statements differ in what follows them - the meaning leg's three, then
// the opener's own (searchQOpenerArguments) - and each caller appends what it binds, so no
// caller counts this list's length to splice around it.
func searchQueryBase(parameters searchParameters) []any {
	return []any{parameters.text, parameters.projectArgument(), parameters.limit,
		parameters.queryReading().firstTerm(), headlineOptions, parameters.offset,
		contracts.SearchKindDepth, searchFusionK}
}

// searchQOpenerArguments is searchQOpener's own four, which both statements end with: the issues
// the query names by key, and the three filters every leg is narrowed by, the date filter its
// start; and a fifth, its end, for a search that names one, which runs a statement that binds it
// (searchQOpenerIn, searchUntil).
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

// searchQueryArguments binds the keyword statement's parameters (the keyword statement of the
// present, searchKinds.statements and searchBM25QueryBody, before the bm25 read's answer, and
// searchAsOfQuery at a cut), in the order searchQueryBody's comment names them: the base eight,
// then searchQOpener's own from $9, the acting credential at searchSeenParam, the caller's
// viewer after it, and searchOriginLateral's two (appendSearchOrigins). The meaning statement
// of the present (searchBM25MeaningPage) takes the same values with the meaning leg's three
// between them (searchMeaningQueryArguments).
func searchQueryArguments(ctx context.Context, parameters searchParameters) []any {
	arguments := append(searchQueryBase(parameters), searchQOpenerArguments(parameters)...)
	arguments = append(arguments, refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer))
	return appendSearchOrigins(ctx, arguments, parameters.trees)
}

// searchMeaningQueryArguments binds the meaning statement of the present's (searchBM25MeaningPage)
// and searchAsOfMeaningQuery's: the base eight, the meaning leg's
// three at $9-$11, the opener's own from $12, then the acting credential at
// searchMeaningSeenParam, the caller's viewer after it and searchOriginLateral's two, each
// appended to the one before it as relatedSearch appends the check's own, so that a parameter
// added to the base moves the opener's own along with them rather than being bound in their place.
func searchMeaningQueryArguments(ctx context.Context, parameters searchParameters, vector []float32, identity string) []any {
	arguments := append(searchQueryBase(parameters), embed.Literal(vector), searchMeaningFloor, identity)
	arguments = append(arguments, searchQOpenerArguments(parameters)...)
	arguments = append(arguments, refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer))
	return appendSearchOrigins(ctx, arguments, parameters.trees)
}

// searchAppliedFilters is the filters this search narrowed every leg by, which a bar shows as its
// chips: each is absent from the answer when the request named none.
func searchAppliedFilters(parameters searchParameters) model.SearchFilters {
	filters := model.SearchFilters{Project: parameters.project, Status: parameters.status, Author: parameters.author}
	if parameters.since != nil {
		filters.UpdatedSince = parameters.since.Format(time.RFC3339Nano)
	}
	return filters
}

// parseSearchFilters reads the three filters a request may narrow every leg by - the issue status
// a row belongs to, who wrote the item it names, and when that item was last written - and writes
// the refusal itself when one of them is repeated, blank or unreadable, each under a code of its
// own, exactly as the project and the page parameters beside them are refused. A filter the
// request leaves out narrows nothing.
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

// searchStatusRefusal is the refusal of a status filter that names no issue status, which both
// versions of the search route answer.
func searchStatusRefusal() *apiError {
	return errorf(apicode.InvalidStatus, "status must be one of %s", strings.Join(model.IssueStatuses, ", "))
}

// searchAuthorTaken reports whether author, already trimmed, is an author filter both versions of
// the search route take: one actor id, holding no whitespace, of at most searchAuthorMax
// characters.
func searchAuthorTaken(author string) bool {
	return searchAuthorPattern.MatchString(author) && itemblocks.Units16(author) <= searchAuthorMax
}

// searchAuthorRefusal is the refusal of an author filter searchAuthorTaken does not take.
func searchAuthorRefusal() *apiError {
	return errorf(apicode.InvalidAuthor,
		"author must be one actor id - a person's login or a session id, with no whitespace - of at most %d characters",
		searchAuthorMax)
}
