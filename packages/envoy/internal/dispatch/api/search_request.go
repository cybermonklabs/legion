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
// broaden is empty for the query as typed, which is what every search runs first and what nearly
// every search runs alone; it holds the rarest words of a query that matched nothing
// (searchRarestWords) on the one second run such a query is given, and the statement then
// searches for those words alone (searchQOpener). excluded is the -word terms the statement ANDs
// onto that OR (readSearchQuery, excludedWords), set with broaden and empty whenever broaden is:
// the query as typed needs none of it, because websearch_to_tsquery is already reading each
// -word in $1 itself. keywordsOnly is the request's own ?keywords_only=true: the search runs the
// keyword statement and makes no embedding call, whatever embedder the deployment configured
// (runSearch). trees is whether the caller reads display trees (wantsDisplayTrees), which each
// hit's snippet is cut and marked into beside its text (scanSearchRows); the answerer's own
// search reads a hit's title and href alone and asks for none.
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
// (searchAsOfQuery, searchAsOfMeaningQuery) and never broadens (runSearch).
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
	broaden        []string
	excluded       string
	reading        *searchReading
	versions       *store.TextVersions
	who            model.Actor
	viewer         model.Viewer
	logKey         string
	// goingScope is set only for a project-scoped short answer. It searches all indexed
	// kinds, but only in projects that the author may read.
	goingScope string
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
// otherwise the one project, empty for every project. A list is cut to the projects the caller may
// read (viewer.Sees, which names every project a viewer that does not see every project may read),
// where any of them is one: a project the caller may not read answers no row of any arm (the arms'
// own access tests), so its rows are not read at all - a walk the readable projects alone fill
// does not come back short and sort them all again. A list naming no project the caller may read
// is kept as it is, and the arms answer nothing.
func (p searchParameters) projectArgument() any {
	if p.projectScope() == searchSeveralProjects {
		if p.viewer.All {
			return p.projects
		}
		readable := slices.DeleteFunc(slices.Clone(p.projects), func(project string) bool {
			return !slices.Contains(p.viewer.Sees, project)
		})
		if len(readable) == 0 {
			return p.projects
		}
		return readable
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
// (searchQueryArguments), the fallback's choice of words (searchRarestWords), the -word terms
// that fallback ANDs onto its OR (runSearch) and the operators the answer reports. A
// searchParameters built without one - the answerer's own search (goingSearch), and the
// package's tests - is read here instead, so the one reading is a saving rather than something
// every caller must remember to take.
func (p searchParameters) queryReading() searchReading {
	if p.reading != nil {
		return *p.reading
	}
	return readSearchQuery(p.text)
}

// searchReading is a query read as the words a person wrote and the operators they wrote around
// them: words are the plain words websearch_to_tsquery ANDs, excluded the -word terms it negates,
// phrase whether the text quotes a phrase and or whether it holds the OR operator. A quoted
// phrase's words are words of their own here, since the fallback searches for the rarest of them;
// the phrase itself stays in the query text, which the statement reads with websearch_to_tsquery
// whatever this reading says.
type searchReading struct {
	words    []string
	excluded []string
	phrase   bool
	or       bool
}

// readSearchQuery reads q as searchReading describes: one pass over its whitespace-separated
// tokens, and the only pass this package makes over a query's text - the snippet window's own
// first term reads the words this pass leaves (firstTerm). A token holding no letter or digit
// is no word of anyone's and is left out of both lists, so a stray dash or ampersand never
// becomes a word of the fallback's own.
func readSearchQuery(q string) searchReading {
	reading := searchReading{phrase: strings.Count(q, `"`) >= 2}
	for _, token := range strings.Fields(q) {
		switch {
		case strings.EqualFold(token, "or"):
			reading.or = true
		case strings.HasPrefix(token, "-"):
			if word := strings.Trim(token[1:], `"`); searchHasWordRune(word) {
				reading.excluded = append(reading.excluded, word)
			}
		default:
			if word := strings.Trim(token, `"`); searchHasWordRune(word) {
				reading.words = append(reading.words, word)
			}
		}
	}
	return reading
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

// excludedWords is the -word terms as the text searchQOpener ANDs onto the fallback's OR of the
// query's rarest words, since ORing those words back in without them would return the rows a
// -word left out. Empty when the query excludes nothing. The query as typed needs none of it:
// websearch_to_tsquery is reading the person's own -word there.
func (r searchReading) excludedWords() string {
	if len(r.excluded) == 0 {
		return ""
	}
	return "-" + strings.Join(r.excluded, " -")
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
	if len(r.excluded) > 0 {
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

// searchOwnIssueKeys is the issues the query names by key, which lead the page
// (searchOwnKeyLead). The issue arm matches explicit and compact key candidates directly, so
// neither form needs a read of its own, and a candidate no issue holds matches nothing. A number
// alone names the issue of that number in each project, in project order, which only this one
// read can answer, and only a query that is a bare number ever pays for it. The search's
// numberScope narrows the lookup to the selected project when there is one. A scoped run only
// looks up keys it may read.
func (s *server) searchOwnIssueKeys(ctx context.Context, parameters searchParameters) ([]string, error) {
	keys, number := searchKeyForms(parameters.text)
	if len(keys) != 0 {
		return keys, nil
	}
	if number == 0 {
		return []string{}, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select i.key from issues i where i.number = $1 and ($2 = '' or i.project_key = $2)
		and `+access.ScopeCoversSQL("i.project_key", "$3")+` order by i.project_key`,
		number, parameters.numberScope(), parameters.goingScope)
	if err != nil {
		return nil, err
	}
	// CollectRows answers a non-nil slice when there are no rows, which is what the statement's
	// $11::text[] needs: '{}' rather than NULL.
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// searchQueryBase is the eight parameters both of search's statements open with, in the order
// searchQuery's own comment names them: the query, the project (projectArgument), the page and
// the two constants. The statements differ in what follows them - the meaning leg's three, then
// the opener's own (searchQOpenerArguments) - and each caller appends what it binds, so no
// caller counts this list's length to splice around it.
func searchQueryBase(parameters searchParameters) []any {
	return []any{parameters.text, parameters.projectArgument(), parameters.limit,
		parameters.queryReading().firstTerm(), headlineOptions, parameters.offset,
		contracts.SearchKindDepth, searchFusionK}
}

// searchQOpenerArguments is searchQOpener's own six, which both statements end with: the
// fallback's words and the words it excludes, the issues the query names by key, and the three
// filters every leg is narrowed by, the date filter its start; and a seventh, its end, for a
// search that names one, which runs a statement that binds it (searchQOpenerIn, searchUntil).
func searchQOpenerArguments(parameters searchParameters) []any {
	keys := parameters.ownKeys
	if keys == nil {
		keys = []string{}
	}
	// Both of the fallback's own values are empty for the query as typed, which is what has the
	// statement read $1 as the whole of the query (searchQOpener).
	broaden := ""
	if len(parameters.broaden) > 0 {
		broaden = strings.Join(parameters.broaden, " or ")
	}
	arguments := []any{broaden, parameters.excluded, keys, parameters.status, parameters.author, parameters.since}
	if parameters.until != nil {
		arguments = append(arguments, parameters.until)
	}
	return arguments
}

// searchQueryArguments binds searchQuery's parameters, in the order its own comment names them:
// the base eight, then searchQOpener's own from $9, then the acting credential at
// searchSeenParam and the caller's viewer after it (q.viewer). searchQueryMeaning takes the same
// values with the meaning leg's three between them (searchMeaningQueryArguments), so this pair is
// the one place that knows what a search binds.
func searchQueryArguments(parameters searchParameters) []any {
	arguments := append(searchQueryBase(parameters), searchQOpenerArguments(parameters)...)
	return append(arguments, refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer))
}

// searchMeaningQueryArguments binds searchQueryMeaning's: the base eight, the meaning leg's
// three at $9-$11, the opener's own from $12, then the acting credential at
// searchMeaningSeenParam and the caller's viewer after it, each appended to the one before it as
// relatedSearch appends the check's own, so that a parameter added to the base moves the opener's
// own along with them rather than being bound in their place.
func searchMeaningQueryArguments(parameters searchParameters, vector []float32, identity string) []any {
	arguments := append(searchQueryBase(parameters), embed.Literal(vector), searchMeaningFloor, identity)
	arguments = append(arguments, searchQOpenerArguments(parameters)...)
	return append(arguments, refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer))
}

// searchRarestWordsSQL is the fallback's choice of words: the words of $1 ordered rarest first,
// the $3 rarest of them answered. Each word is stemmed to its lexeme by the
// configuration every search column is built with ('english'), so the word a person wrote and
// the lexeme the statistics count are the same thing; the lexemes of one query are matched once
// each (distinct on), and the df is summed over the projects in scope - one when the search names
// a project ($2), every project when it names none, and the several of
// searchRarestWordsSeveralSQL, the same statement over the list a search of several names ($2) -
// that the caller may read now ($4, its viewer, access.ProjectClause): a project it may not read
// counts for no word, so the words it broadens by are the words it would broaden by were that
// project never written. A short answer's search (goingCoveredRarestWordsSQL) also sums it over
// those of them its author's scope covers ($5) alone.
//
// The statistics are search_term_stats, the per-project document frequencies the related-terms
// refresh keeps up to date through search_term_queue and the snapshot beside its totals
// (api/related_terms.go, migrations 0139, 20261101182508, 20261101182515). df is the one rarity
// measure this database already has, and the one relatedCoordinationRank's idf is computed from
// (pickRelatedTerms): idf falls as df rises, so ordering by df ascending is ordering by idf
// descending, and no logarithm is taken here that would not change the order. Ties go to the
// word's place in the query, which makes the pick total and the fallback repeatable.
//
// A word the statistics hold no row for is ordered behind every word they do know: it is a word
// written since the last pass counted the project, or a word no item holds at all, and the
// fallback has few enough words that it should spend none of them on a leg matching nothing
// while a word known to match something is left over. Such a word is still kept once the known
// ones run out, which is what broadens a query on a database whose statistics have never been
// built: every word unknown, the order is the query's own and the bound is all that is left of
// the pick.
var (
	searchRarestWordsSQL        = searchRarestWordsIn(searchOneProject, "")
	searchRarestWordsSeveralSQL = searchRarestWordsIn(searchSeveralProjects, "")
	goingCoveredRarestWordsSQL  = searchRarestWordsIn(searchOneProject, " and "+access.ScopeCoversSQL("s.project_key", "$5"))
)

// searchRarestWordsIn is searchRarestWordsSQL with its statistics narrowed by projects, and by
// coverage, an `and` clause or nothing.
func searchRarestWordsIn(projects searchProjectScope, coverage string) string {
	return `
with words as (
  select distinct on (w.lexeme) w.word, w.at, w.lexeme
    from (select t.word, t.at,
                 (select l.lexeme from unnest(to_tsvector('english', t.word)) l limit 1) as lexeme
            from unnest($1::text[]) with ordinality as t(word, at)) w
   where w.lexeme is not null
   order by w.lexeme, w.at
),
df as (
  select s.lexeme, sum(s.ndoc) as ndoc
    from search_term_stats s
   where s.lexeme in (select lexeme from words) and ` + projects.of("s.project_key") + `
     and ` + access.ProjectClause("s.project_key", "$4") + coverage + `
   group by s.lexeme
)
select w.word from words w left join df on df.lexeme = w.lexeme
 order by df.ndoc nulls last, w.at
 limit $3`
}

// searchRarestWords is the fallback's own words: the searchBroadenWords rarest words of the
// query (searchRarestWordsSQL). It is the one extra statement the fallback costs, and it runs for
// no search whose query as typed matched anything (runSearch).
//
// A query of one word is its own rarest word, and the OR of one word is the AND of it, so such a
// query is not broadened at all and pays for no statement here.
func (s *server) searchRarestWords(ctx context.Context, parameters searchParameters) ([]string, error) {
	words := parameters.queryReading().words
	if len(words) < 2 {
		return nil, nil
	}
	statement := searchRarestWordsSQL
	arguments := []any{words, parameters.projectArgument(), searchBroadenWords, access.VisibilityArgument(parameters.viewer)}
	switch {
	case parameters.goingScope != "":
		statement = goingCoveredRarestWordsSQL
		arguments = append(arguments, parameters.goingScope)
	case parameters.projectScope() == searchSeveralProjects:
		statement = searchRarestWordsSeveralSQL
	}
	rows, err := s.deps.Store.Pool.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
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
