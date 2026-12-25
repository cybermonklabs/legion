package githubfake

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type armedRule struct {
	rule   Rule
	seq    int
	counts RuleCounts
}

type ruleShelf struct {
	named map[string][]*armedRule
	every []*armedRule
}

func ruleKey(class, repository string) string {
	return class + "\x00" + strings.ToLower(repository)
}

func (f *Fake) armRule(r *http.Request) answer {
	if r.Method != http.MethodPost {
		return methodNotAllowed(http.MethodPost)
	}
	var told Rule
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&told); err != nil {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": "githubfake: a rule's body is no Rule: " + err.Error()})
	}
	told.Match = cmp.Or(told.Match, RuleMatchAll)
	matched, known := routeByClass[told.Class]
	var refusal string
	switch {
	case told.ID == "":
		refusal = "githubfake: a rule names no id"
	case !known || !strings.HasPrefix(matched.pattern, "/repos/{owner}/{repo}"):
		refusal = fmt.Sprintf("githubfake: the rule %s names %q, no route class of a repository", told.ID, told.Class)
	case told.Match != RuleMatchAll && told.Match != RuleMatchAny:
		refusal = fmt.Sprintf("githubfake: the rule %s matches %q, neither %s nor %s", told.ID, told.Match, RuleMatchAll, RuleMatchAny)
	case told.Match == RuleMatchAny && len(told.Names) == 0:
		refusal = fmt.Sprintf("githubfake: the rule %s matches any of no names", told.ID)
	case told.Status != 0 && (told.Status < 400 || told.Status > 599):
		refusal = fmt.Sprintf("githubfake: the rule %s answers %d, no refusal", told.ID, told.Status)
	case told.Times < 0 || told.Status != 0 && told.Times == 0:
		refusal = fmt.Sprintf("githubfake: the rule %s answers %d %d times", told.ID, told.Status, told.Times)
	}
	if _, err := ownerOf(told.Repository); refusal == "" && err != nil {
		refusal = err.Error()
	}
	if refusal != "" {
		return jsonAnswer(http.StatusBadRequest, map[string]string{"message": refusal})
	}
	told.Names = slices.Clone(told.Names)
	f.mu.Lock()
	if before := f.rules[told.ID]; before != nil {
		f.shelve(before, false)
	}
	f.ruleSeq++
	armed := &armedRule{rule: told, seq: f.ruleSeq}
	f.rules[told.ID] = armed
	f.shelve(armed, true)
	f.armedRules.Store(int64(len(f.rules)))
	f.mu.Unlock()
	_, _ = fmt.Fprintf(f.log, "githubfake: rule %s armed on %s of %s naming %s %q, answering %d %d times\n",
		told.ID, told.Class, told.Repository, told.Match, told.Names, told.Status, told.Times)
	return noContent()
}

func (f *Fake) shelve(armed *armedRule, put bool) {
	key := ruleKey(armed.rule.Class, armed.rule.Repository)
	shelf := f.ruleShelves[key]
	if shelf == nil {
		shelf = &ruleShelf{named: map[string][]*armedRule{}}
		f.ruleShelves[key] = shelf
	}
	place := func(list []*armedRule) []*armedRule {
		if put {
			return append(list, armed)
		}
		return slices.DeleteFunc(list, func(held *armedRule) bool { return held == armed })
	}
	names := armed.rule.Names
	if armed.rule.Match == RuleMatchAll && len(names) > 0 {
		names = names[:1]
	}
	if len(names) == 0 {
		shelf.every = place(shelf.every)
	}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		shelf.named[name] = place(shelf.named[name])
	}
}

func (f *Fake) applyRules(matched route, params map[string]string, r *http.Request) (answer, bool) {
	if f.armedRules.Load() == 0 || params["owner"] == "" || params["repo"] == "" {
		return answer{}, false
	}
	phrases := pathPhrases(r)
	f.mu.Lock()
	defer f.mu.Unlock()
	shelf := f.ruleShelves[ruleKey(matched.class, params["owner"]+"/"+params["repo"])]
	if shelf == nil {
		return answer{}, false
	}
	candidates := slices.Clone(shelf.every)
	for phrase := range phrases {
		candidates = append(candidates, shelf.named[phrase]...)
	}
	slices.SortFunc(candidates, func(a, b *armedRule) int { return a.seq - b.seq })
	candidates = slices.Compact(candidates)
	var refusing *armedRule
	named := func(name string) bool { return phrases[name] }
	for _, armed := range candidates {
		if armed.rule.Match == RuleMatchAny && !slices.ContainsFunc(armed.rule.Names, named) ||
			armed.rule.Match == RuleMatchAll && !allOf(armed.rule.Names, named) {
			continue
		}
		armed.counts.Matched++
		if refusing == nil && armed.rule.Status != 0 && armed.counts.Refused < armed.rule.Times {
			armed.counts.Refused++
			refusing = armed
		}
	}
	if refusing == nil {
		return answer{}, false
	}
	return jsonAnswer(refusing.rule.Status, map[string]string{"message": "githubfake: refused by rule " + refusing.rule.ID}), true
}

func allOf(names []string, named func(string) bool) bool {
	for _, name := range names {
		if !named(name) {
			return false
		}
	}
	return true
}

func pathPhrases(r *http.Request) map[string]bool {
	segments := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	if len(segments) < 4 || segments[0] != "repos" {
		return nil
	}
	var tokens []string
	var joined []bool
	for _, segment := range segments[3:] {
		unescaped, err := url.PathUnescape(segment)
		if err != nil {
			unescaped = segment
		}
		for side, part := range strings.Split(unescaped, "...") {
			for k, token := range strings.Split(part, "/") {
				tokens = append(tokens, token)
				joined = append(joined, k > 0 || side == 0 && len(tokens) > 1)
			}
		}
	}
	phrases := make(map[string]bool, len(tokens)*(len(tokens)+1)/2)
	for i := range tokens {
		phrase := tokens[i]
		phrases[phrase] = true
		for j := i + 1; j < len(tokens) && joined[j]; j++ {
			phrase += "/" + tokens[j]
			phrases[phrase] = true
		}
	}
	return phrases
}

var routeByClass = classesOf(routes)

func classesOf(table []route) map[string]route {
	byClass := make(map[string]route, len(table))
	for _, held := range table {
		byClass[held.class] = held
	}
	return byClass
}

// DependencyOf is the dependency (Dependency*) a request r of route class (as Counts.Requests names
// classes) is counted under in Counts.Dependencies: a GET of a head's check runs, check suites,
// workflow runs or jobs, or commit statuses, DependencyCI; GET .../commits/{sha}/pulls,
// DependencyCommitPulls; GET /repos/{owner}/{repo}, DependencyDefaultBranch; GET
// .../pulls/{number}, DependencyMergeState; GET .../pulls/{number}/commits, .../git/commits/{sha}
// and .../commits/{ref}, and a comparison of 100 or more commits a page (250 where the read asks
// for no page size, as GitHub answers), DependencyCommitMessages; a comparison of fewer a page with
// a side that is no whole sha, and GET .../git/ref/heads/{branch}, DependencyOnBranch; a comparison
// of two whole shas asking per_page=1&page=2 and nothing else, DependencyFixedComparison, and of
// two whole shas in any other shape of fewer than 100 a page, DependencyComparisonOtherPage; POST
// .../access_tokens, GET /app/installations and /app/installations/{installation}, and GET
// /repos/{owner}/{repo}/installation, DependencyToken; a GraphQL query (POST /graphql, read from
// r's body) by the first of these whose fields it selects anywhere: statusCheckRollup,
// checkSuites, checkRuns or status, DependencyCI; mergeable or mergeStateStatus,
// DependencyMergeState; message, messageHeadline or messageBody, DependencyCommitMessages;
// defaultBranchRef, baseRef, headRef, ref or refs, DependencyOnBranch; any other request,
// DependencyOther.
func DependencyOf(class string, r *http.Request) string {
	matched, known := routeByClass[class]
	if !known {
		return DependencyOther
	}
	params, _ := matchSegments(matched.segments, strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/"))
	return matched.dependencyOf(r, params)
}

func (matched route) dependencyOf(r *http.Request, params map[string]string) string {
	if matched.dependency == nil {
		return DependencyOther
	}
	return matched.dependency(r, params)
}

func dependsOn(dependency string) func(*http.Request, map[string]string) string {
	return func(*http.Request, map[string]string) string { return dependency }
}

func comparisonDependency(r *http.Request, params map[string]string) string {
	if comparePageSize(r) >= 100 {
		return DependencyCommitMessages
	}
	base, head, _ := strings.Cut(params["basehead"], "...")
	switch {
	case !wholeSHA.MatchString(base) || !wholeSHA.MatchString(head):
		return DependencyOnBranch
	case fixedComparisonShape(r.URL.Query()):
		return DependencyFixedComparison
	default:
		return DependencyComparisonOtherPage
	}
}

func fixedComparisonShape(query url.Values) bool {
	return len(query) == 2 && slices.Equal(query["per_page"], []string{"1"}) && slices.Equal(query["page"], []string{"2"})
}

func comparePageSize(r *http.Request) int {
	query := r.URL.Query()
	if !query.Has("per_page") && !query.Has("page") {
		return compareUnpaged
	}
	perPage, err := strconv.Atoi(query.Get("per_page"))
	if err != nil || perPage < 1 {
		return comparePerPage
	}
	return min(perPage, comparePerPageMost)
}

var dependencies = []string{
	DependencyCI, DependencyCommitPulls, DependencyDefaultBranch, DependencyMergeState, DependencyCommitMessages,
	DependencyOnBranch, DependencyFixedComparison, DependencyComparisonOtherPage, DependencyToken, DependencyOther,
}
