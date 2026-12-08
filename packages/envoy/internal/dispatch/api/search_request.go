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
// nil for no bound: /api/v1 names since alone. ownKeys is the issues the query names by key, in
// the order the page lists them, which runSearch reads before any statement runs
// (searchOwnIssueKeys), and empty when the query names none. stopWordsOnly is whether
// runSearch found that no plain word of the query gives PostgreSQL a lexeme, every one of them a
// stop word (ranksFirstAtACut); runSearch reads it only for a search at a cut, and it is false
// wherever runSearch did not read it (a search of the present, a query that names an issue by
// key, the answerer's own search and the package's tests), and the words alone then choose.
// broaden is empty for the query as typed, which is what every search runs first and what nearly
// every search runs alone; it holds the rarest words of a query that matched nothing
// (searchRarestWords) on the one second run such a query is given, and the statement then
// searches for those words alone (searchQOpener). excluded is the terms the query negates, each a
// -word or a -"quoted phrase" (readSearchQuery, excludedWords), which a search of the present
// binds on every run (runSearch) and a search at a cut binds on none: the broadened run ANDs them
// onto that OR, the query as typed reads each such term in $1 itself, and the placement holds each
// issue it adds to them (searchPlacement). keywordsOnly is the request's own ?keywords_only=true:
// the search runs the keyword statement and makes no embedding call, whatever embedder the
// deployment configured (runSearch). trees is whether the
// caller reads display trees (wantsDisplayTrees), which each hit's snippet is cut and marked into
// beside its text (scanSearchRows); the answerer's own search reads a hit's title and href alone
// and asks for none. countNone is the request's own ?count=none: its answer carries no count
// (searchParameters.countAnswer), which the bar's keystroke request asks for; false, the zero
// value, is ?count=capped, which a request that names no count reads.
//
// who is the credential the search acts for, which every statement binds after its own
// parameters (searchQueryArguments) so that no read answers a node that credential may not see
// (refs.VisibilityArg). The zero actor proves no author, which is what the answerer's own
// search and the package's tests read as.
//
// viewer is what the search's caller may see (access.Resolve, callerViewer), which every
// statement binds last, after who (searchSees), so that no read answers a row of a project the
// caller may not read: the projects of package access, the rule every other read of Dispatch
// keeps. The zero viewer sees no project, so a search built without one answers nothing; the
// package's tests that read every project bind the server's own (model.ServerViewer).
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
	countNone      bool
	ownKeys        []string
	stopWordsOnly  bool
	broaden        []string
	excluded       string
	reading        *searchReading
	versions       *store.TextVersions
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
// validated) and every later reader of it takes from here: the text the search embeds and the
// check that the query has a word at all (runSearch), the snippet window's first term
// (searchQueryArguments), the fallback's choice of words (searchRarestWords), the excluded terms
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
// them: words are the plain words websearch_to_tsquery ANDs, excluded the terms it negates, each
// a -word or a -"quoted phrase", phrase whether the text quotes a phrase and or whether it holds
// the OR operator. A quoted phrase's words are words of their own here, since the fallback
// searches for the rarest of them; the phrase itself stays in the query text, which the statement
// reads with websearch_to_tsquery whatever this reading says. A negated phrase is one element of
// excluded, its words joined by single spaces, and none of its words is in words: words, joined
// by single spaces, is the text the search embeds (runSearch), which must hold no word the person
// asked to leave out.
type searchReading struct {
	words    []string
	excluded []string
	phrase   bool
	or       bool
}

// readSearchQuery reads q as searchReading describes, in one pass over its characters: the only
// pass this package makes over a query's text (firstTerm reads the words it leaves). It follows
// websearch_to_tsquery's operators and quotes, not every rule of its punctuation.
//
// Outside a phrase, whitespace and a quote end a term. A dash is a negation of the next term
// that holds a word, or of the next phrase: every dash of a term holding no letter or digit, and
// each leading dash of a term that holds one, flips it, so an odd count negates and an even one
// does not (`- beta` and `-beta` exclude beta, `-- beta` reads it as a word). A term holding no
// letter or digit is no word, so a stray dash or ampersand never becomes a word of the fallback's
// own or of the text the search embeds; a term's trailing dashes are no part of its word. `or` in
// any case is the OR operator, unless a dash waits for it, which `or` then cancels; a negation
// nothing follows is dropped.
//
// A quote opens a phrase, which runs to the next quote or to the end of the query; the text
// before the quote is a term of its own and the text after the closing quote starts a new one, so
// `alpha"beta gamma"` is the word alpha and a phrase. Inside a phrase - and or are no operators:
// each piece between whitespace, its dashes at either end dropped, is a word of the phrase. A
// negated phrase is one excluded term, its words joined by single spaces, so `-"two words" x`
// reads words [x] and excluded ["two words"], and the search never embeds a word the person
// excluded.
func readSearchQuery(q string) searchReading {
	reading := searchReading{phrase: strings.Count(q, `"`) >= 2}
	// dashes is how many dashes wait for the next term that holds a word, or the next phrase.
	dashes := 0
	readTerm := func(term string) {
		switch {
		case strings.EqualFold(term, "or"):
			reading.or = reading.or || dashes == 0
			dashes = 0
		case !searchHasWordRune(term):
			dashes += strings.Count(term, "-")
		default:
			word := strings.TrimLeft(term, "-")
			dashes += len(term) - len(word)
			word = strings.TrimRight(word, "-")
			if dashes%2 == 1 {
				reading.excluded = append(reading.excluded, word)
			} else {
				reading.words = append(reading.words, word)
			}
			dashes = 0
		}
	}
	readPhrase := func(body string) {
		negated := dashes%2 == 1
		dashes = 0
		var excluded strings.Builder
		for piece := range strings.FieldsSeq(body) {
			piece = strings.Trim(piece, "-")
			switch {
			case !searchHasWordRune(piece):
			case !negated:
				reading.words = append(reading.words, piece)
			default:
				if excluded.Len() > 0 {
					excluded.WriteByte(' ')
				}
				excluded.WriteString(piece)
			}
		}
		if excluded.Len() > 0 {
			reading.excluded = append(reading.excluded, excluded.String())
		}
	}
	for rest := q; rest != ""; {
		end := strings.IndexFunc(rest, func(r rune) bool { return r == '"' || unicode.IsSpace(r) })
		switch {
		case end < 0:
			readTerm(rest)
			rest = ""
		case rest[end] != '"':
			readTerm(rest[:end])
			rest = strings.TrimLeftFunc(rest[end:], unicode.IsSpace)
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

// excludedWords is the excluded terms as the text searchQOpener ANDs onto the fallback's OR of the
// query's rarest words, since ORing those words back in without them would return the rows an
// excluded term left out. Each is written as websearch_to_tsquery reads the person's own: a phrase
// of several words, the one term that holds a space, as -"two words", so the fallback still
// leaves out the rows that hold those words as a phrase rather than every row holding either
// word, and a word as -word. Empty when the query excludes nothing. The query as typed needs none
// of it: websearch_to_tsquery is reading the person's own terms there.
func (r searchReading) excludedWords() string {
	var text strings.Builder
	for _, term := range r.excluded {
		if text.Len() > 0 {
			text.WriteByte(' ')
		}
		text.WriteByte('-')
		if strings.Contains(term, " ") {
			text.WriteByte('"')
			text.WriteString(term)
			text.WriteByte('"')
			continue
		}
		text.WriteString(term)
	}
	return text.String()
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
	// searchIssueKeyPattern is a query that is wholly one issue key as a person writes it in the
	// bar (searchKeyForms): the key itself (CORE-1042), the same in any case (core-1042), or the
	// key with a space where the hyphen is (CORE 1042), which is what a person typing fast writes.
	// searchCompactIssueKeyPattern is a query that is wholly one word that may be a key written
	// without its hyphen (acme1), whose candidate keys searchKeyForms reads.
	searchIssueKeyPattern        = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]{1,9})[-\s]+([0-9]{1,9})$`)
	searchCompactIssueKeyPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{2,18}$`)
	// searchIssueNumberPattern is a query that is wholly an issue number (1042), which names the
	// issue of that number in the project the request reads it in (numberScope), or in every
	// project at once.
	searchIssueNumberPattern = regexp.MustCompile(`^([0-9]{1,9})$`)
	// searchIssueKeyInWordPattern is an issue key wherever it stands in a plain word of a longer
	// query (searchKeysIn): alone (CORE-1042), in any case (core-1042), inside punctuation
	// (CORE-1042's, "(CORE-1042)") or inside a link (dispatch://CORE-1042/spec). Only the
	// hyphen form is a key there. Beside other words, a word and a number with a space between
	// them, or a number alone, is far more often a version, a count or a date than an issue -
	// `linux 5 kernel`, `deploy 3 now` - and reading it as one would put an issue of that number
	// above every row the words match. The word boundaries keep a key from starting or ending
	// inside a longer run of letters, digits and underscores, so `infra-12abc` names nothing.
	searchIssueKeyInWordPattern = regexp.MustCompile(`\b([A-Za-z][A-Za-z0-9]{1,9})-([0-9]{1,9})\b`)
	// searchAuthorPattern is the shape of the author filter's value: one actor id, which holds no
	// whitespace and is never blank.
	searchAuthorPattern = regexp.MustCompile(`^\S+$`)
)

// searchKeyForms reads the whole query as one key, compact key candidates, or a bare issue
// number. The keyword issue arm resolves the candidates by primary key, and the keys a longer
// query holds are searchKeysIn's to read.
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

// searchKeysIn is the keys words hold, read inside each word wherever a key stands in it
// (searchIssueKeyInWordPattern) and spelled as searchKeyForms spells a key - the project upper
// case, the number without its leading zeros, so core-012 is CORE-12 - in the order the words
// name them, each once: that order is the order the page lists them in (searchPlacement),
// and a key written twice is still one issue. It reads no table, for the reason searchKeyForms
// reads none: the issue arm matches the keys against issues' primary key, so a word that only
// looks like a key, such as gpt-4 or utf-8, matches no issue and leads nothing.
//
// Atoi cannot fail, as in searchKeyForms: the pattern matches at most nine digits.
func searchKeysIn(words []string) []string {
	keys := []string{}
	for _, word := range words {
		for _, match := range searchIssueKeyInWordPattern.FindAllStringSubmatch(word, -1) {
			number, _ := strconv.Atoi(match[2])
			if key := fmt.Sprintf("%s-%d", strings.ToUpper(match[1]), number); !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	return keys
}

// searchOwnIssueKeys is the issues the query names by key, in the order they lead the page
// (searchPlacement, and at a cut searchOwnKeyLead). A query that is wholly one key, one word that
// may be a key without its hyphen, or one number is read as that first (searchKeyForms). A key
// form names its candidate keys and needs no read of its own: the issue arm matches the keys it is
// given, and matches nothing when no issue holds one. A number alone names the issue of that
// number in each project, which only this one read can answer, and only a query that is a bare
// number ever pays for it; numberScope is the project it is read in, which names that project's
// issue alone, and without one every matching issue, in project order.
//
// Any other query of the present names each key its plain words hold (searchKeysIn), wherever it
// stands among them, so `SRCH-12 follow-up`, or a link a person pasted, answers the issue it
// names first and the rows its words match after it. The words are the query's reading
// (searchReading.words) and not its text, so a key inside an excluded term, `-SRCH-12 retry` or
// a negated phrase, names nothing: the person asked to leave it out. A search at a cut reads the
// whole query alone and names nothing else, since its statements keep main's text and with it the
// issues main's search at a cut put first (searchAsOfQuery).
func (s *server) searchOwnIssueKeys(ctx context.Context, parameters searchParameters) ([]string, error) {
	keys, number := searchKeyForms(parameters.text)
	switch {
	case len(keys) != 0:
		return keys, nil
	case number != 0:
		rows, err := s.deps.Store.Pool.Query(ctx,
			`select key from issues where number = $1 and ($2 = '' or project_key = $2) order by project_key`, number, parameters.numberScope())
		if err != nil {
			return nil, err
		}
		// CollectRows answers a non-nil slice when there are no rows, which is what the
		// statement's $11::text[] needs: '{}' rather than NULL.
		return pgx.CollectRows(rows, pgx.RowTo[string])
	case parameters.versions != nil:
		return []string{}, nil
	}
	return searchKeysIn(parameters.queryReading().words), nil
}

// searchQueryBase is the eight parameters both of search's statements open with, in the order
// searchQuery's own comment names them: the query, the project (projectArgument), the page and
// the two constants, the depth each kind's list is read to and the k of the statement's fusion.
// The statements differ in what follows them - the meaning leg's three, then the opener's own
// (searchQOpenerArguments) - and each caller appends what it binds, so no caller counts this
// list's length to splice around it.
//
// k is the fused CTE's own: searchRankFusionK for a search of the present, which fuses by rank
// (searchRankFusedSQL), and searchFusionK at a cut, whose statements keep main's weighted sum
// (searchFusedSQL) and with it main's k.
func searchQueryBase(parameters searchParameters) []any {
	k := searchRankFusionK
	if parameters.versions != nil {
		k = searchFusionK
	}
	return []any{parameters.text, parameters.projectArgument(), parameters.limit,
		parameters.queryReading().firstTerm(), headlineOptions, parameters.offset,
		contracts.SearchKindDepth, k}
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
	// broaden is empty for the query as typed, which is what has the statement read $1 as the
	// whole of the query (searchQOpener); excluded is read beside it on the broadened run alone, and
	// by the placement on every run that binds it (searchPlacement).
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
// searchSeenParam and the reader's projects after it (searchSees). searchQueryMeaning takes the
// same values with the meaning leg's three between them (searchMeaningQueryArguments), so this
// pair is the one place that knows what a search binds.
func searchQueryArguments(parameters searchParameters) []any {
	arguments := append(searchQueryBase(parameters), searchQOpenerArguments(parameters)...)
	return append(arguments, refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer))
}

// searchMeaningQueryArguments binds searchQueryMeaning's: the base eight, the meaning leg's
// three at $9-$11, the opener's own from $12, then the acting credential at
// searchMeaningSeenParam and the reader's projects after it, each appended to the one before it
// as relatedSearch appends the check's own, so that a parameter added to the base moves the
// opener's own along with them rather than being bound in their place.
func searchMeaningQueryArguments(parameters searchParameters, vector []float32, identity string) []any {
	arguments := append(searchQueryBase(parameters), embed.Literal(vector), searchMeaningFloor, identity)
	arguments = append(arguments, searchQOpenerArguments(parameters)...)
	return append(arguments, refs.VisibilityArg(parameters.who), access.VisibilityArgument(parameters.viewer))
}

// searchRarestWordsSQL is the fallback's choice of words: the distinct lexemes of $1 ordered
// rarest first, the $3 rarest of them answered. Each word is stemmed to its lexeme by the
// configuration every search column is built with ('english'); stop words are dropped, and each
// distinct lexeme keeps its first word in query order (distinct on).
//
// Each word is counted at search time over the rows of search_items (migration 20261201082431)
// that this search may give the reader, reading no table of precomputed counts:
//   - project scope: $2 in its one-project (empty for every project) or several-projects form
//     (searchRarestWordsSeveralSQL), matching the keyword list's searchProjectScope;
//   - visibility: refs.VisibleEnd over (si.node_kind, si.node_id) bound to the acting credential
//     ($4, refs.VisibilityArg), matching the keyword arms' visibility predicate for every kind;
//   - project access: the rule of package access over the row's own project_key, or over the
//     item's own row where it holds none (searchItemAccess), bound to the reader's projects ($5,
//     access.VisibilityArgument), the rule the keyword arms' kinds CTE binds, so a word a row of a
//     project the reader may not read holds counts nothing;
//   - lexeme match: si.search @@ <quoted lexeme>::tsquery, served by the GIN index
//     search_items_search (migration 20261202203343).
//
// Counts run only when the query holds more distinct lexemes than $3: with $3 or fewer distinct
// lexemes every word is kept in query order and no row of search_items is read. Each word's count
// stops at searchBroadenCountCap (a limit inside its subquery), so below the cap the order is
// exact and at the cap ties go to the word's place in the query, which makes the pick total and
// repeatable. A word with no readable match (count 0) is ordered behind every word that matches at
// least one readable row, so the fallback spends none of its slots on a word matching nothing
// while words matching readable items remain, and still keeps zero-match words once matched ones
// run out.
//
// The statement is parametric on $3 so the same choice can take searchBroadenWords (5) for
// broadening or a larger limit (such as 64) when another caller needs one.
var (
	searchRarestWordsSQL        = searchRarestWordsIn(searchOneProject)
	searchRarestWordsSeveralSQL = searchRarestWordsIn(searchSeveralProjects)
)

// searchRarestWordsIn is searchRarestWordsSQL narrowed by projects.
func searchRarestWordsIn(projects searchProjectScope) string {
	return `
with words as materialized (
  select distinct on (w.lexeme) w.word, w.at, w.lexeme
    from (select t.word, t.at,
                 (select l.lexeme from unnest(to_tsvector('english', t.word)) l limit 1) as lexeme
            from unnest($1::text[]) with ordinality as t(word, at)) w
   where w.lexeme is not null
   order by w.lexeme, w.at
),
needs_count as (
  select (select count(*) from words) > $3 as yes
)
select w.word
  from words w
 cross join needs_count n
 order by nullif(
   case when n.yes then (
     select count(*) from (
       select 1
         from search_items si
        where si.search @@ ('''' || replace(replace(w.lexeme, '\', '\\'), '''', '''''') || '''')::tsquery
          and ` + projects.of("si.project_key") + `
          and ` + refs.VisibleEnd(searchRowKinds, "si.node_kind", "si.node_id", true, "$4") + `
          and ` + searchItemAccess("si.kind", "si.id", "null::text", "si.project_key", "$5") + `
        limit ` + strconv.Itoa(searchBroadenCountCap) + `
     ) hits
   ) end, 0) nulls last,
   w.at
 limit $3`
}

// searchRarestWords is the fallback's own words: the limit rarest words of the query
// (searchRarestWordsSQL), counted over the rows of search_items this search may give the reader
// inside a transaction bounded by searchStatementBound (beginKeywordScan). It is the one extra
// statement the fallback costs, and it runs for no search whose query as typed matched anything
// (runSearch).
//
// A query of one word is its own rarest word, and the OR of one word is the AND of it, so such a
// query is not broadened at all and pays for no statement here.
func (s *server) searchRarestWords(ctx context.Context, parameters searchParameters, limit int) ([]string, error) {
	words := parameters.queryReading().words
	if len(words) < 2 {
		return nil, nil
	}
	bound := searchStatementBound
	tx, err := s.beginKeywordScan(ctx, bound)
	if err != nil {
		return nil, searchEndedAt(err, bound)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if s.rarestWordsQuery != nil {
		selected, err := s.rarestWordsQuery(ctx, tx, parameters, limit)
		if err != nil {
			return nil, searchEndedAt(err, bound)
		}
		return selected, nil
	}
	statement := searchRarestWordsSQL
	if parameters.projectScope() == searchSeveralProjects {
		statement = searchRarestWordsSeveralSQL
	}
	rows, err := tx.Query(ctx, statement, words, parameters.projectArgument(), limit, refs.VisibilityArg(parameters.who),
		access.VisibilityArgument(parameters.viewer))
	if err != nil {
		return nil, searchEndedAt(err, bound)
	}
	selected, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, searchEndedAt(err, bound)
	}
	return selected, nil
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
