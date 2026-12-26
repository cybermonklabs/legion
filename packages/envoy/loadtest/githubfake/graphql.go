package githubfake

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

func prepareGraphQLCosts(table []GraphQLCost) ([]GraphQLCost, []byte, error) {
	if table == nil {
		return nil, nil, nil
	}
	encoded, err := json.Marshal(table)
	if err != nil {
		return nil, nil, fmt.Errorf("githubfake: encode GraphQL costs: %w", err)
	}
	var prepared []GraphQLCost
	if err := json.Unmarshal(encoded, &prepared); err != nil {
		return nil, nil, fmt.Errorf("githubfake: decode GraphQL costs: %w", err)
	}
	seen := map[string]int{}
	for i, entry := range prepared {
		if strings.TrimSpace(entry.Kind) == "" {
			return nil, nil, fmt.Errorf("githubfake: GraphQL cost entry %d has no kind", i+1)
		}
		fingerprint, err := hex.DecodeString(entry.QuerySHA256)
		if err != nil || len(fingerprint) != sha256.Size || entry.QuerySHA256 != strings.ToLower(entry.QuerySHA256) {
			return nil, nil, fmt.Errorf("githubfake: GraphQL cost entry %d has no lowercase SHA-256 query fingerprint", i+1)
		}
		if entry.Cost < 1 {
			return nil, nil, fmt.Errorf("githubfake: GraphQL cost entry %d has cost %d, less than one point", i+1, entry.Cost)
		}
		if strings.TrimSpace(entry.Source) == "" {
			return nil, nil, fmt.Errorf("githubfake: GraphQL cost entry %d has no source", i+1)
		}
		key, err := json.Marshal(entry)
		if err != nil {
			return nil, nil, fmt.Errorf("githubfake: encode GraphQL cost entry %d: %w", i+1, err)
		}
		if previous, duplicate := seen[string(key)]; duplicate {
			return nil, nil, fmt.Errorf("githubfake: GraphQL cost entry %d duplicates entry %d", i+1, previous)
		}
		seen[string(key)] = i + 1
	}
	return prepared, encoded, nil
}

func (f *Fake) graphQLPrice(query string, variables map[string]any) (GraphQLCost, string) {
	sum := sha256.Sum256([]byte(query))
	fingerprint := hex.EncodeToString(sum[:])
	for _, entry := range f.graphQLCosts[fingerprint] {
		matched := true
		for name, want := range entry.Variables {
			value, present := variables[name]
			if !present || !reflect.DeepEqual(value, want) {
				matched = false
				break
			}
		}
		if matched {
			return entry, fingerprint
		}
	}
	return GraphQLCost{Cost: 1}, fingerprint
}

func (c *call) graphQL() answer {
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(io.LimitReader(c.request.Body, 1<<20)).Decode(&request); err != nil {
		return unhandledAnswer("a body that is no GraphQL request: " + err.Error())
	}
	set, err := parseGraphQL(request.Query)
	if err != nil {
		return unhandledAnswer("a query it cannot read: " + err.Error())
	}
	price, fingerprint := c.fake.graphQLPrice(request.Query, request.Variables)
	query := graphQLQuery{variables: request.Variables, types: c.fake.graphQLTypes()}
	data, err := query.answer(c.fake.queryRoot(price.Cost), set)
	if err != nil {
		return unhandledAnswer("a query it cannot answer: " + err.Error())
	}
	c.fake.mu.Lock()
	if price.Kind == "" {
		c.fake.graphQLPricing.Unpriced[fingerprint]++
	} else {
		c.fake.graphQLPricing.Priced[price.Kind]++
	}
	c.fake.mu.Unlock()
	answer := jsonAnswer(http.StatusOK, map[string]any{"data": data})
	answer.cost = price.Cost
	return answer
}

type selection struct {
	alias, name string
	arguments   map[string]any
	on          string
	children    []selection
}

type variable string

type graphQLObject struct {
	typename string
	fields   map[string]func(arguments map[string]any) any
}

type graphQLNull struct{ of func() *graphQLObject }

type graphQLList struct {
	items []*graphQLObject
	of    func() *graphQLObject
	also  []func() *graphQLObject
}

type graphQLQuery struct {
	variables map[string]any
	types     map[string]*graphQLObject
}

func (q graphQLQuery) answer(object *graphQLObject, set []selection) (map[string]any, error) {
	out := make(map[string]any, len(set))
	for _, s := range set {
		if s.on != "" {
			if s.on != object.typename {
				of, ok := q.types[s.on]
				if !ok {
					return nil, fmt.Errorf("a fragment on %s, a type the fake does not hold", s.on)
				}
				if _, err := q.answer(of, s.children); err != nil {
					return nil, err
				}
				continue
			}
			part, err := q.answer(object, s.children)
			if err != nil {
				return nil, err
			}
			maps.Copy(out, part)
			continue
		}
		key := cmp.Or(s.alias, s.name)
		if s.name == "__typename" {
			out[key] = object.typename
			continue
		}
		field, ok := object.fields[s.name]
		if !ok {
			return nil, fmt.Errorf("the field %s.%s", object.typename, s.name)
		}
		arguments := make(map[string]any, len(s.arguments))
		for name, value := range s.arguments {
			arguments[name] = q.resolve(value)
		}
		value, err := q.shape(field(arguments), s, object.typename)
		if err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, nil
}

func (q graphQLQuery) shape(value any, s selection, parent string) (any, error) {
	_, isObject := value.(*graphQLObject)
	_, isNull := value.(graphQLNull)
	_, isList := value.(graphQLList)
	if isObject || isNull || isList {
		if len(s.children) == 0 {
			return nil, fmt.Errorf("the field %s.%s with no selection", parent, s.name)
		}
	} else if len(s.children) != 0 {
		return nil, fmt.Errorf("a selection of the scalar field %s.%s", parent, s.name)
	}
	switch value := value.(type) {
	case *graphQLObject:
		return q.answer(value, s.children)
	case graphQLNull:
		_, err := q.answer(value.of(), s.children)
		return nil, err
	case graphQLList:
		if len(value.items) == 0 {
			_, err := q.answer(value.of(), s.children)
			return []any{}, err
		}
		list := make([]any, 0, len(value.items))
		for _, item := range value.items {
			answered, err := q.answer(item, s.children)
			if err != nil {
				return nil, err
			}
			list = append(list, answered)
		}
		return list, nil
	default:
		return value, nil
	}
}

func (q graphQLQuery) resolve(value any) any {
	switch value := value.(type) {
	case variable:
		return q.variables[string(value)]
	case []any:
		resolved := make([]any, len(value))
		for i, item := range value {
			resolved[i] = q.resolve(item)
		}
		return resolved
	case map[string]any:
		resolved := make(map[string]any, len(value))
		for name, item := range value {
			resolved[name] = q.resolve(item)
		}
		return resolved
	default:
		return value
	}
}

func (f *Fake) graphQLTypes() map[string]*graphQLObject {
	f.typesOnce.Do(func() {
		types := map[string]*graphQLObject{}
		for queue := []*graphQLObject{f.queryRoot(1)}; len(queue) > 0; queue = queue[1:] {
			object := queue[0]
			if _, seen := types[object.typename]; seen {
				continue
			}
			types[object.typename] = object
			for _, name := range slices.Sorted(maps.Keys(object.fields)) {
				switch value := object.fields[name](map[string]any{}).(type) {
				case *graphQLObject:
					queue = append(queue, value)
				case graphQLNull:
					queue = append(queue, value.of())
				case graphQLList:
					queue = append(queue, value.of())
					for _, member := range value.also {
						queue = append(queue, member())
					}
				}
			}
		}
		f.types = types
	})
	return f.types
}

type fields = map[string]func(arguments map[string]any) any

func scalar(value any) func(map[string]any) any {
	return func(map[string]any) any { return value }
}

func object(made func() *graphQLObject) func(map[string]any) any {
	return func(map[string]any) any { return made() }
}

func objectOf(typename string, of fields) *graphQLObject {
	return &graphQLObject{typename: typename, fields: of}
}

func connection(typename string, nodes func() []*graphQLObject, of func() *graphQLObject, more fields, also ...func() *graphQLObject) func(map[string]any) any {
	return func(arguments map[string]any) any {
		all := nodes()
		from := 0
		if after, ok := strings.CutPrefix(stringArgument(arguments, "after"), cursorPrefix); ok {
			if n, err := strconv.Atoi(after); err == nil && n >= 0 {
				from = min(n, len(all))
			}
		}
		to := len(all)
		if first, ok := intArgument(arguments, "first"); ok {
			to = min(from+max(first, 0), len(all))
		}
		if last, ok := intArgument(arguments, "last"); ok {
			from = max(to-max(last, 0), from)
		}
		var start, end any
		if from < to {
			start, end = cursorPrefix+strconv.Itoa(from), cursorPrefix+strconv.Itoa(to)
		}
		page := fields{
			"nodes":      scalar(graphQLList{items: all[from:to], of: of, also: also}),
			"totalCount": scalar(len(all)),
			"pageInfo": object(func() *graphQLObject {
				return objectOf("PageInfo", fields{
					"hasNextPage": scalar(to < len(all)), "hasPreviousPage": scalar(from > 0), "endCursor": scalar(end), "startCursor": scalar(start),
				})
			}),
		}
		maps.Copy(page, more)
		return objectOf(typename, page)
	}
}

const cursorPrefix = "fake:"

func none() []*graphQLObject { return nil }

const example = "example/example"

func (f *Fake) queryRoot(cost int) *graphQLObject {
	return objectOf("Query", fields{
		"repository": func(arguments map[string]any) any {
			owner, name := stringArgument(arguments, "owner"), stringArgument(arguments, "name")
			if owner == "" || name == "" {
				return graphQLNull{of: func() *graphQLObject { return f.repositoryObject(example) }}
			}
			return f.repositoryObject(owner + "/" + name)
		},
		"search": func(arguments map[string]any) any {
			found := f.mergedSearch(stringArgument(arguments, "query"))
			return connection("SearchResultItemConnection", func() []*graphQLObject { return found },
				func() *graphQLObject { return f.pullRequestObject(example, 1) }, fields{"issueCount": scalar(len(found))})(arguments)
		},
		"rateLimit": object(func() *graphQLObject { return objectOf("RateLimit", fields{"cost": scalar(cost)}) }),
	})
}

func (f *Fake) mergedSearch(query string) []*graphQLObject {
	var repositories, authors []string
	var from, to time.Time
	var merged bool
	for _, term := range strings.Fields(query) {
		key, value, _ := strings.Cut(term, ":")
		switch key {
		case "repo":
			repositories = append(repositories, value)
		case "author":
			authors = append(authors, value)
		case "is":
			merged = merged || value == "merged"
		case "merged":
			start, end, _ := strings.Cut(value, "..")
			from, _ = time.Parse(time.RFC3339, start)
			to, _ = time.Parse(time.RFC3339, end)
		}
	}
	if !merged || from.IsZero() || to.IsZero() {
		return nil
	}
	searched := appSlug
	if len(authors) > 0 {
		searched = authors[0]
	}
	var found []*graphQLObject
	for _, full := range repositories {
		numbers, facts := f.mergedPulls(full)
		for _, number := range numbers {
			fact := facts[number]
			if fact.at.Before(from) || !fact.at.Before(to) || fact.author != "" && len(authors) > 0 && !slices.Contains(authors, fact.author) {
				continue
			}
			pull := f.pullRequestObject(full, number)
			if fact.author == "" {
				pull.fields["author"] = object(func() *graphQLObject { return objectOf("User", fields{"login": scalar(searched)}) })
			}
			found = append(found, pull)
		}
	}
	return found
}

func (f *Fake) repositoryObject(full string) *graphQLObject {
	return objectOf("Repository", fields{
		"nameWithOwner": scalar(full),
		"databaseId":    scalar(repositoryPayload(full)["id"]),
		"visibility":    scalar("PUBLIC"),
		"isPrivate":     scalar(false),
		"defaultBranchRef": object(func() *graphQLObject {
			branch := f.defaultBranchOf(full)
			return objectOf("Ref", fields{
				"name":   scalar(branch),
				"target": object(func() *graphQLObject { return f.commitObject(full, f.branchSHA(full, branch)) }),
			})
		}),
		"mergeQueue": object(func() *graphQLObject {
			return objectOf("MergeQueue", fields{
				"entries": connection("MergeQueueEntryConnection", none, func() *graphQLObject { return f.mergeQueueEntryObject(full) }, nil),
			})
		}),
		"pullRequests": connection("PullRequestConnection", func() []*graphQLObject {
			var open []*graphQLObject
			for _, number := range f.openPulls(full) {
				open = append(open, f.pullRequestObject(full, number))
			}
			return open
		}, func() *graphQLObject { return f.pullRequestObject(full, 1) }, nil),
		"pullRequest": func(arguments map[string]any) any {
			number, ok := intArgument(arguments, "number")
			if !ok {
				return graphQLNull{of: func() *graphQLObject { return f.pullRequestObject(full, 1) }}
			}
			return f.pullRequestObject(full, number)
		},
		"object": func(arguments map[string]any) any {
			sha := stringArgument(arguments, "oid")
			if expression := stringArgument(arguments, "expression"); sha == "" && expression != "" {
				if _, path, ok := strings.Cut(expression, ":"); ok && path != "" {
					return f.blobObject()
				}
				sha = expression
				if !wholeSHA.MatchString(sha) {
					sha = f.branchSHA(full, expression)
				}
			}
			if sha == "" {
				return graphQLNull{of: func() *graphQLObject { return f.commitObject(full, f.branchSHA(full, f.defaultBranchOf(full))) }}
			}
			return f.commitObject(full, sha)
		},
	})
}

func (f *Fake) blobObject() *graphQLObject {
	return objectOf("Blob", fields{"byteSize": scalar(0), "isBinary": scalar(false), "isTruncated": scalar(false), "text": scalar("")})
}

func (f *Fake) commitObject(full, sha string) *graphQLObject {
	rollup := func() *graphQLObject { return objectOf("StatusCheckRollup", fields{"state": scalar("SUCCESS")}) }
	file := func() *graphQLObject {
		return objectOf("TreeEntry", fields{"object": object(f.blobObject)})
	}
	statusContext := func() *graphQLObject {
		return objectOf("StatusContext", fields{"context": scalar(""), "state": scalar("SUCCESS"), "description": scalar(""),
			"targetUrl": scalar(""), "createdAt": scalar(recorded)})
	}
	status := func() *graphQLObject {
		return objectOf("Status", fields{"context": func(map[string]any) any { return graphQLNull{of: statusContext} }})
	}
	return objectOf("Commit", fields{
		"oid": scalar(sha),
		"statusCheckRollup": func(map[string]any) any {
			if drawCount(f.checkRuns, sha) == 0 {
				return graphQLNull{of: rollup}
			}
			return rollup()
		},
		"file": func(arguments map[string]any) any {
			if stringArgument(arguments, "path") == "" {
				return graphQLNull{of: file}
			}
			return file()
		},
		"checkSuites": connection("CheckSuiteConnection", none, func() *graphQLObject { return f.checkSuiteObject(full, sha) }, nil),
		"status":      func(map[string]any) any { return graphQLNull{of: status} },
	})
}

func (f *Fake) checkSuiteObject(full, sha string) *graphQLObject {
	return objectOf("CheckSuite", fields{
		"app":    object(func() *graphQLObject { return objectOf("App", fields{"databaseId": scalar(actionsAppID)}) }),
		"commit": object(func() *graphQLObject { return f.commitObject(full, sha) }),
		"checkRuns": connection("CheckRunConnection", none, func() *graphQLObject {
			return objectOf("CheckRun", fields{
				"databaseId": scalar(1), "name": scalar("check-1"), "status": scalar("COMPLETED"), "conclusion": scalar("SUCCESS"),
				"completedAt": scalar(recorded),
			})
		}, nil),
	})
}

func (f *Fake) mergeQueueEntryObject(full string) *graphQLObject {
	return objectOf("MergeQueueEntry", fields{
		"headCommit":  object(func() *graphQLObject { return f.commitObject(full, f.branchSHA(full, f.defaultBranchOf(full))) }),
		"position":    scalar(0),
		"state":       scalar("QUEUED"),
		"pullRequest": object(func() *graphQLObject { return f.pullRequestObject(full, 1) }),
	})
}

// ReviewCount is how many reviews the pull request whose head is sha holds, each an approval of
// that head by a reviewer of its own: none, one or two, and for one head in fifty 21, one more than
// the merge window's reconcile reads on a page of a pull request's reviews (20), so a load run
// reads the next page of some pull request's reviews, as production's does.
func ReviewCount(sha string) int {
	sum := sha256.Sum256([]byte("reviews " + sha))
	n := binary.BigEndian.Uint64(sum[:8])
	if n%50 == 0 {
		return 21
	}
	return int(n % 3)
}

func (f *Fake) pullRequestObject(full string, number int) *graphQLObject {
	facts := f.pullOf(full, number)
	head := facts.head
	state, created, updated, merged, author := "OPEN", recorded, recorded, any(nil), cmp.Or(facts.author, appSlug)
	base := cmp.Or(facts.baseRef, defaultBranch)
	if facts.closed {
		state = "CLOSED"
	}
	var labels []*graphQLObject
	if facts.merged != nil {
		at := facts.merged.at
		state, created, updated, merged = "MERGED", at.Add(-time.Hour), at, at
		author = cmp.Or(facts.merged.author, author)
		for _, name := range facts.merged.labels {
			labels = append(labels, objectOf("Label", fields{"name": scalar(name)}))
		}
	}
	actor := func(login string) func() *graphQLObject {
		return func() *graphQLObject { return objectOf("User", fields{"login": scalar(login)}) }
	}
	decision := "REVIEW_REQUIRED"
	if ReviewCount(head) > 0 {
		decision = "APPROVED"
	}
	review := func(i int) *graphQLObject {
		return objectOf("PullRequestReview", fields{
			"databaseId": scalar(int64(number)*1000 + int64(i)), "state": scalar("APPROVED"),
			"submittedAt": scalar(recorded.Add(time.Duration(i) * time.Minute)), "author": object(actor("reviewer-" + strconv.Itoa(i))),
			"commit": object(func() *graphQLObject { return f.commitObject(full, head) }),
		})
	}
	movedAt := func() time.Time { return time.Now().UTC().Truncate(time.Second) }
	added := func() *graphQLObject {
		return objectOf("AddedToMergeQueueEvent", fields{"id": scalar("event"), "createdAt": scalar(movedAt())})
	}
	removed := func() *graphQLObject {
		return objectOf("RemovedFromMergeQueueEvent", fields{
			"id": scalar("event"), "createdAt": scalar(movedAt()), "reason": scalar(nil),
			"beforeCommit": object(func() *graphQLObject { return f.commitObject(full, head) }),
		})
	}
	return objectOf("PullRequest", fields{
		"number":            scalar(number),
		"state":             scalar(state),
		"title":             scalar(cmp.Or(facts.title, "Pull request "+strconv.Itoa(number))),
		"url":               scalar("https://github.com/" + full + "/pull/" + strconv.Itoa(number)),
		"createdAt":         scalar(created),
		"updatedAt":         scalar(updated),
		"mergedAt":          scalar(merged),
		"headRefOid":        scalar(head),
		"headRefName":       scalar(cmp.Or(facts.headRef, "head-"+strconv.Itoa(number))),
		"baseRefName":       scalar(base),
		"isCrossRepository": scalar(false),
		"isDraft":           scalar(false),
		"mergeable":         scalar("MERGEABLE"),
		"reviewDecision":    scalar(decision),
		"stack": scalar(graphQLNull{of: func() *graphQLObject {
			return objectOf("PullRequestStack", fields{"number": scalar(number), "baseRefName": scalar(base)})
		}}),
		"author": object(actor(author)),
		"labels": connection("LabelConnection", func() []*graphQLObject { return labels }, func() *graphQLObject { return objectOf("Label", fields{"name": scalar("label")}) }, nil),
		"latestOpinionatedReviews": connection("PullRequestReviewConnection", func() []*graphQLObject {
			reviews := make([]*graphQLObject, ReviewCount(head))
			for i := range reviews {
				reviews[i] = review(i + 1)
			}
			return reviews
		}, func() *graphQLObject { return review(1) }, nil),
		"timelineItems": func(arguments map[string]any) any {
			asked, filtered := arguments["itemTypes"].([]any)
			var moves []*graphQLObject
			for _, move := range []struct {
				item string
				of   func() *graphQLObject
			}{{"ADDED_TO_MERGE_QUEUE_EVENT", added}, {"REMOVED_FROM_MERGE_QUEUE_EVENT", removed}} {
				if !filtered || slices.Contains(asked, any(move.item)) {
					moves = append(moves, move.of())
				}
			}
			return connection("PullRequestTimelineItemsConnection", func() []*graphQLObject { return moves }, removed, nil, added)(arguments)
		},
		"commits": connection("PullRequestCommitConnection", func() []*graphQLObject { return []*graphQLObject{f.pullRequestCommitObject(full, head)} },
			func() *graphQLObject { return f.pullRequestCommitObject(full, head) }, nil),
	})
}

func (f *Fake) pullRequestCommitObject(full, head string) *graphQLObject {
	return objectOf("PullRequestCommit", fields{"commit": object(func() *graphQLObject { return f.commitObject(full, head) })})
}

func stringArgument(arguments map[string]any, name string) string {
	text, _ := arguments[name].(string)
	return text
}

func intArgument(arguments map[string]any, name string) (int, bool) {
	number, ok := arguments[name].(float64)
	if !ok || number != float64(int(number)) {
		return 0, false
	}
	return int(number), true
}
