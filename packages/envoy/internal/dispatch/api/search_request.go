package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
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
// hit's snippet is cut and marked into beside its text (scanSearchRows); the answerer's own
// search reads a hit's title and href alone and asks for none.
//
// who is the credential the search acts for, which every statement binds last
// (searchQueryArguments) so that no read answers a node that credential may not see
// (refs.VisibilityArg). The zero actor proves no author, which is what the answerer's own
// search and the package's tests read as.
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
	versions       *store.TextVersions
	who            model.Actor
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

// projectArgument is what $2 binds: the list of projects a search of several names, and
// otherwise the one project, empty for every project.
func (p searchParameters) projectArgument() any {
	if p.projectScope() == searchSeveralProjects {
		return p.projects
	}
	return p.project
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

// queryReading is this search's text read as words and operators, which the search route reads
// once for the whole request (the search handler sets reading from the text it has just
// validated) and every later reader of it takes from here: the snippet window's first term
// (searchQueryArguments), the words the bm25 read ranks by and the operands its conditions are
// built from (searchBM25ReadArguments, readSearchConditions) and the operators the answer reports. A
// searchParameters built without one - the answerer's own search (goingSearch), and the
// package's tests - is read here instead, so the one reading is a saving rather than something
// every caller must remember to take.
func (p searchParameters) queryReading() searchReading {
	if p.reading != nil {
		return *p.reading
	}
	return readSearchQuery(p.text)
}

// searchReading is a query read as websearch_to_tsquery reads it (scanSearchQuery): words are the
// words search ranks by, each plain word and each word of a quoted phrase, none of a negated
// operand's; phrase, or and exclude say whether the query quotes a phrase, joins two operands by
// OR and negates one; and operands is every operand with a word in it, which the conditions an
// item must meet are built from (searchConditionsSQL).
type searchReading struct {
	words    []string
	phrase   bool
	or       bool
	exclude  bool
	operands []searchOperand
	// dashes is the longest run of dashes the query writes before one operand, or at its end
	// (searchQueryDashesMax).
	dashes int
}

// searchOperand is one operand of a query as websearch_to_tsquery reads it: a quoted phrase or a
// word, its text without its quotes and its leading dashes, negated where an odd number of dashes
// leads it, and the group it stands in, the run of operands between two ORs.
type searchOperand struct {
	group   int
	text    string
	phrase  bool
	negated bool
}

// readSearchQuery reads q as searchReading describes, from its operands (scanSearchQuery): the
// one pass this package makes over a query's words - the snippet window's own first term reads the
// words it leaves (firstTerm). A phrase's words are its text's runs between spaces and operator
// characters, each without its leading dashes, so `"red -ferry"` ranks by red and ferry. A run
// holding no letter or digit is no word of anyone's, so a stray dash never becomes a word, and the
// word or, which websearch_to_tsquery reads as a word where no operand precedes or follows it
// (`OR astrolabe`), is an English stop word, so it ranks nothing and opens no snippet.
func readSearchQuery(q string) searchReading {
	var reading searchReading
	operands, dashes := scanSearchQuery(q)
	reading.dashes = dashes
	for _, operand := range operands {
		if operand.group > 0 {
			reading.or = true
		}
		if !searchHasWordRune(operand.text) {
			continue
		}
		reading.operands = append(reading.operands, operand)
		reading.phrase = reading.phrase || operand.phrase
		reading.exclude = reading.exclude || operand.negated
		if operand.negated {
			continue
		}
		for _, word := range strings.FieldsFunc(operand.text, func(r rune) bool { return r < utf8.RuneSelf && searchQueryDelimiter(byte(r)) }) {
			if word = strings.TrimLeft(word, "-"); searchHasWordRune(word) && !strings.EqualFold(word, "or") {
				reading.words = append(reading.words, word)
			}
		}
	}
	return reading
}

// scanSearchQuery reads q's operands as Postgres's websearch_to_tsquery reads them
// (gettoken_query_websearch, src/backend/utils/adt/tsquery.c, with the word rules of
// gettoken_tsvector in tsvector_parser.c). Waiting for an operand, each dash is a NOT on the next
// one, a double quote opens a phrase that runs to the next double quote or to the end of q, and any
// other run of text up to a space, a double quote, an operator character or a colon is a word.
// After an operand, the word or, in any case, is the OR operator where neither a letter, a digit, a
// dash nor an underscore follows it and some operand comes after it; any other text begins the
// next operand, ANDed to this one. Operator characters are skipped in both states, and a space is
// ASCII white space alone, as C's isspace on one byte reads it. An OR starts a new group, a dash
// that no operand follows negates nothing, and an operand's text keeps the dashes, colons and
// spaces inside it. It answers the operands and the longest run of dashes before one of them or
// at q's end, each dash of which is a NOT Postgres's parser holds on its stack until the operand.
func scanSearchQuery(q string) ([]searchOperand, int) {
	var operands []searchOperand
	group, negations, dashes, waiting := 0, 0, 0, true
	for i := 0; i < len(q); {
		c := q[i]
		if !waiting {
			switch {
			case searchOrOperatorAt(q, i):
				group++
				waiting = true
				i += 2
			case searchQuerySpace(c) || searchQueryOperator(c):
				i++
			default:
				waiting = true
			}
			continue
		}
		switch {
		case c == '-':
			negations++
			dashes = max(dashes, negations)
			i++
		case c == '"':
			text := q[i+1:]
			next := len(q)
			if end := strings.IndexByte(text, '"'); end >= 0 {
				text, next = text[:end], i+1+end+1
			}
			operands = append(operands, searchOperand{group: group, text: text, phrase: true, negated: negations%2 == 1})
			negations, waiting, i = 0, false, next
		case searchQuerySpace(c) || searchQueryOperator(c):
			i++
		default:
			end := i + 1
			for end < len(q) && !searchQueryDelimiter(q[end]) && q[end] != ':' {
				end++
			}
			operands = append(operands, searchOperand{group: group, text: q[i:end], negated: negations%2 == 1})
			negations, waiting, i = 0, false, end
		}
	}
	return operands, dashes
}

// searchOrOperatorAt answers whether q holds the OR operator at i, as parse_or_operator in
// tsquery.c reads it: the letters or in any case, then a character that is no letter, digit,
// dash or underscore, and some text other than spaces after that character.
func searchOrOperatorAt(q string, i int) bool {
	if len(q) < i+3 || !strings.EqualFold(q[i:i+2], "or") {
		return false
	}
	next, size := utf8.DecodeRuneInString(q[i+2:])
	if next == '-' || next == '_' || unicode.IsLetter(next) || unicode.IsDigit(next) {
		return false
	}
	return strings.TrimLeft(q[i+2+size:], " \t\n\v\f\r") != ""
}

// searchQueryDelimiter is a byte that ends a word of a query: a space, a double quote or an
// operator character (searchQueryOperator).
func searchQueryDelimiter(c byte) bool {
	return searchQuerySpace(c) || c == '"' || searchQueryOperator(c)
}

// searchQuerySpace is a space as websearch_to_tsquery reads one: C's isspace on one byte.
func searchQuerySpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

// searchQueryOperator is an operator character of tsquery's own syntax, which
// websearch_to_tsquery skips (ISOPERATOR in tsvector_parser.c).
func searchQueryOperator(c byte) bool {
	return c == '!' || c == '&' || c == '|' || c == '(' || c == ')' || c == '<'
}

func searchHasWordRune(value string) bool {
	return strings.ContainsFunc(value, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

// firstTerm is the word the snippet window opens on ($4, searchQueryArguments): the first plain
// word of the query, the operators a person wrote around it skipped, which this reading has
// already set apart from the words it negates and the OR between them. Empty for a query of no
// plain words at all, which is what a snippet of the whole text takes.
func (r searchReading) firstTerm() string {
	if len(r.words) == 0 {
		return ""
	}
	return r.words[0]
}

// operators names the operator forms this query was read as using, in the order the bar shows
// them, each the contract's own word for it so the string Dispatch writes and the string the bar
// compares against cannot drift apart.
func (r searchReading) operators() []string {
	operators := []string{}
	if r.phrase {
		operators = append(operators, contracts.SearchOperatorPhrase)
	}
	if r.or {
		operators = append(operators, contracts.SearchOperatorOr)
	}
	if r.exclude {
		operators = append(operators, contracts.SearchOperatorExclude)
	}
	return operators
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
	// searchAuthorPattern is the shape of the author filter's value: one actor id, which holds no
	// whitespace and is never blank.
	searchAuthorPattern = regexp.MustCompile(`^\S+$`)
)

// searchKeyForms reads the whole query as one key, compact key candidates, or a bare issue
// number. The keyword issue arm resolves the candidates by primary key.
func searchKeyForms(q string) (keys []string, number int) {
	text := strings.TrimSpace(q)
	if match := searchIssueKeyPattern.FindStringSubmatch(text); match != nil {
		parsed, _ := strconv.Atoi(match[2])
		return []string{fmt.Sprintf("%s-%d", strings.ToUpper(match[1]), parsed)}, 0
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
			if split <= 10 {
				parsed, _ := strconv.Atoi(text[split:])
				keys = append(keys, fmt.Sprintf("%s-%d", strings.ToUpper(text[:split]), parsed))
			}
		}
	}
	return keys, 0
}

// searchOwnIssueKeys resolves bare numbers in project order. The issue arm matches explicit
// and compact key candidates directly, so neither form needs a separate database read.
func (s *server) searchOwnIssueKeys(ctx context.Context, q, scope string) ([]string, error) {
	keys, number := searchKeyForms(q)
	if len(keys) != 0 {
		return keys, nil
	}
	if number == 0 {
		return []string{}, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx,
		`select key from issues where number = $1 and ($2 = '' or project_key = $2) order by project_key`, number, scope)
	if err != nil {
		return nil, err
	}
	// CollectRows answers a non-nil slice when there are no rows, which is what the statement's
	// $11::text[] needs: '{}' rather than NULL.
	return pgx.CollectRows(rows, pgx.RowTo[string])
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
// then searchQOpener's own from $9, then the acting credential at searchSeenParam. The meaning
// statement of the present (searchBM25MeaningPage) takes the same values with the meaning leg's
// three between them (searchMeaningQueryArguments), so this pair is the one place that knows what
// a search binds.
func searchQueryArguments(parameters searchParameters) []any {
	arguments := append(searchQueryBase(parameters), searchQOpenerArguments(parameters)...)
	return append(arguments, refs.VisibilityArg(parameters.who))
}

// searchMeaningQueryArguments binds the meaning statement of the present's (searchBM25MeaningPage)
// and searchAsOfMeaningQuery's: the base eight, the meaning leg's
// three at $9-$11, the opener's own from $12, then the acting credential at
// searchMeaningSeenParam, each appended to the one before it as relatedSearch appends the
// check's own, so that a parameter added to the base moves the opener's own along with them
// rather than being bound in their place.
func searchMeaningQueryArguments(parameters searchParameters, vector []float32, identity string) []any {
	arguments := append(searchQueryBase(parameters), embed.Literal(vector), searchMeaningFloor, identity)
	arguments = append(arguments, searchQOpenerArguments(parameters)...)
	return append(arguments, refs.VisibilityArg(parameters.who))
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
