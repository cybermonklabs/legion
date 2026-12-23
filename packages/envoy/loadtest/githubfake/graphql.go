package githubfake

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// graphQL answers POST /graphql: the query's document is parsed (parseGraphQL) and answered field
// by field from the objects of the fake's schema (queryRoot), with the request's variables. The
// schema holds the facts the REST answers hold: a pull request is at the head the copy's heads
// list for it (pullOf), a commit's rollup is the state of its check runs (headCheckRuns), a pull
// request's reviews are drawn from its head (ReviewCount), a search of merged pull requests finds
// the copy's merged heads and the merges the fake was told of (mergedSearch), a file is empty,
// and there is no merge queue and no timeline event. A document the fake cannot read, a field its
// schema does not hold, and a fragment on a type it does not hold or with a field that type does
// not hold, are a query it cannot answer: ServeHTTP answers it 501 and counts it unhandled, as it
// does a REST path no route names, so a query the fake does not know shows in a run as a count,
// never as data that lacks what its reader needs.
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
	query := graphQLQuery{variables: request.Variables, types: c.fake.graphQLTypes()}
	data, err := query.answer(c.fake.queryRoot(), set)
	if err != nil {
		return unhandledAnswer("a query it cannot answer: " + err.Error())
	}
	return jsonAnswer(http.StatusOK, map[string]any{"data": data})
}

// selection is one selection of a GraphQL document: a field, under its alias where it has one,
// with its arguments and its own selections, or an inline fragment (... on T) whose selections
// apply to an object of type on alone.
type selection struct {
	alias, name string
	arguments   map[string]any
	on          string
	children    []selection
}

// variable is an argument's value that names a variable of the request ($name).
type variable string

// graphQLObject is one object of the fake's schema: its type's name and its fields. A field
// answers a scalar, a *graphQLObject, a graphQLNull or a graphQLList from its arguments.
type graphQLObject struct {
	typename string
	fields   map[string]func(arguments map[string]any) any
}

// graphQLNull is an object field's null, with an object of its type that the field's selection
// is answered against and dropped, so a field the schema does not hold is refused where the answer
// is null too.
type graphQLNull struct{ of func() *graphQLObject }

// graphQLList is a list field's items, with an item of its type that the selection of an empty
// list is answered against and dropped, for the same reason, and, for a field whose items are of
// a union, an item of each other type of it (also).
type graphQLList struct {
	items []*graphQLObject
	of    func() *graphQLObject
	also  []func() *graphQLObject
}

// graphQLQuery is one query being answered: the request's variables, and the schema's types.
type graphQLQuery struct {
	variables map[string]any
	types     map[string]*graphQLObject
}

// answer is what set selects of object, each field under its alias or its name. A fragment on a
// type object is not selects nothing of it, and is answered against an object of its type
// (graphQLTypes) and dropped, so a field that type does not hold is refused as one of object's is.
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

// shape is value, the answer of s's field of an object of type parent, as s selects it.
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

// resolve is value with each variable it names replaced by the request's value of it, null where
// the request gives none.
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

// graphQLTypes is each type of the fake's schema by its name, an object of it, against which a
// fragment on a type its object is not is checked (graphQLQuery.answer). They are found once by
// walking the schema from its root: each field of each object answered with no argument, and each
// object, null's object and list item (a union's members among them) it answers, so every type the
// schema answers anywhere is a type a fragment may name.
func (f *Fake) graphQLTypes() map[string]*graphQLObject {
	f.typesOnce.Do(func() {
		types := map[string]*graphQLObject{}
		for queue := []*graphQLObject{f.queryRoot()}; len(queue) > 0; queue = queue[1:] {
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

// fields are an object's fields by name.
type fields = map[string]func(arguments map[string]any) any

// scalar is a field that answers value whatever its arguments.
func scalar(value any) func(map[string]any) any {
	return func(map[string]any) any { return value }
}

// object is a field that answers the object made whatever its arguments.
func object(made func() *graphQLObject) func(map[string]any) any {
	return func(map[string]any) any { return made() }
}

// objectOf is an object of typename with fields.
func objectOf(typename string, of fields) *graphQLObject {
	return &graphQLObject{typename: typename, fields: of}
}

// connection is a connection field of the items nodes makes, of the type of, and of the types also
// makes where its items are of a union: the page its arguments ask for (first, or last, after a
// cursor the field gave), with more fields beside them.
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

// cursorPrefix begins each cursor of the fake's connections, which names the place it ends at.
const cursorPrefix = "fake:"

// none is the items of a connection that holds none.
func none() []*graphQLObject { return nil }

// example is the repository an object of the schema that holds none (a null's, an empty list's
// item) is made in.
const example = "example/example"

// queryRoot is the schema's root: a repository by its owner and name; the search, which finds the
// merged pull requests the fake knows (mergedSearch); and the query's rate limit, whose cost is the
// one point the fake charges each query (charge).
func (f *Fake) queryRoot() *graphQLObject {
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
		"rateLimit": object(func() *graphQLObject { return objectOf("RateLimit", fields{"cost": scalar(1)}) }),
	})
}

// mergedSearch answers a search of merged pull requests, in the form the server's delivery package
// writes it (repo:OWNER/NAME for each repository, is:pr is:merged, merged:FROM..TO in RFC 3339,
// and author:LOGIN for each author), with each merged pull request of each repository named whose
// merge time is FROM or later and before TO. The window is half-open, so the halves of a window
// that the server splits find each once. GitHub finds only pull requests of an author named: a
// merge the fake was told of is found where the search names its author, or names none, and a
// merged head of the copy, which names none, is the first author the search names. Any other
// search finds nothing.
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

// repositoryObject is the repository full (owner/name), as its REST answer (repositoryPayload)
// names it, with main its default branch at its tip (branchSHA), an empty merge queue, since the
// fake holds no queue, and its open pull requests (openPulls), in the order of their numbers.
func (f *Fake) repositoryObject(full string) *graphQLObject {
	return objectOf("Repository", fields{
		"nameWithOwner": scalar(full),
		"databaseId":    scalar(repositoryPayload(full)["id"]),
		"visibility":    scalar("PUBLIC"),
		"isPrivate":     scalar(false),
		"defaultBranchRef": object(func() *graphQLObject {
			return objectOf("Ref", fields{
				"name":   scalar(defaultBranch),
				"target": object(func() *graphQLObject { return f.commitObject(full, f.branchSHA(full, defaultBranch)) }),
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
		// A commit by its whole sha (oid), or by a ref (expression), which resolves as the REST
		// read of a branch's commit does; an expression of a ref and a path (<ref>:<path>) is the
		// file at that path, which, as the REST read of one is, is empty.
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
				return graphQLNull{of: func() *graphQLObject { return f.commitObject(full, f.branchSHA(full, defaultBranch)) }}
			}
			return f.commitObject(full, sha)
		},
	})
}

// blobObject is a file of a commit: empty, as the REST read of one is.
func (f *Fake) blobObject() *graphQLObject {
	return objectOf("Blob", fields{"byteSize": scalar(0), "isBinary": scalar(false), "isTruncated": scalar(false), "text": scalar("")})
}

// commitObject is the commit at sha of repository full: its rollup is SUCCESS where its head has
// check runs (headCheckRuns, each of which succeeded) and null where it has none; each of its
// files is empty (blobObject); and it has no check suite of an approval check's App.
func (f *Fake) commitObject(full, sha string) *graphQLObject {
	rollup := func() *graphQLObject { return objectOf("StatusCheckRollup", fields{"state": scalar("SUCCESS")}) }
	file := func() *graphQLObject {
		return objectOf("TreeEntry", fields{"object": object(f.blobObject)})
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
	})
}

// checkSuiteObject is a check suite at sha, the item an empty list of a commit's suites is
// answered against.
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

// mergeQueueEntryObject is an entry of the merge queue of full, the item its empty list is
// answered against.
func (f *Fake) mergeQueueEntryObject(full string) *graphQLObject {
	return objectOf("MergeQueueEntry", fields{
		"headCommit":  object(func() *graphQLObject { return f.commitObject(full, f.branchSHA(full, defaultBranch)) }),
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

// pullRequestObject is pull request number of repository full as its REST read answers it (pullOf):
// at its head; open, closed where the copy holds it closed, or merged at its merge time, by its
// author and with its labels where the fake was told of the merge; with the reviews its head draws
// (ReviewCount), no stack and no timeline event, of either of the two types the server reads a merge
// queue's events as.
func (f *Fake) pullRequestObject(full string, number int) *graphQLObject {
	facts := f.pullOf(full, number)
	head := facts.head
	state, created, updated, merged, author := "OPEN", recorded, recorded, any(nil), appSlug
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
	// GitHub's decision follows the reviews the head draws: each is an approval.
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
	return objectOf("PullRequest", fields{
		"number":            scalar(number),
		"state":             scalar(state),
		"title":             scalar("Pull request " + strconv.Itoa(number)),
		"url":               scalar("https://github.com/" + full + "/pull/" + strconv.Itoa(number)),
		"createdAt":         scalar(created),
		"updatedAt":         scalar(updated),
		"mergedAt":          scalar(merged),
		"headRefOid":        scalar(head),
		"headRefName":       scalar("head-" + strconv.Itoa(number)),
		"baseRefName":       scalar("main"),
		"isCrossRepository": scalar(false),
		"isDraft":           scalar(false),
		"mergeable":         scalar("MERGEABLE"),
		"reviewDecision":    scalar(decision),
		"stack": scalar(graphQLNull{of: func() *graphQLObject {
			return objectOf("PullRequestStack", fields{"number": scalar(number), "baseRefName": scalar("main")})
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
		"timelineItems": connection("PullRequestTimelineItemsConnection", none, func() *graphQLObject {
			return objectOf("RemovedFromMergeQueueEvent", fields{
				"id": scalar("event"), "createdAt": scalar(recorded), "reason": scalar(nil),
				"beforeCommit": object(func() *graphQLObject { return f.commitObject(full, head) }),
			})
		}, nil, func() *graphQLObject {
			return objectOf("AddedToMergeQueueEvent", fields{"id": scalar("event"), "createdAt": scalar(recorded)})
		}),
		"commits": connection("PullRequestCommitConnection", func() []*graphQLObject { return []*graphQLObject{f.pullRequestCommitObject(full, head)} },
			func() *graphQLObject { return f.pullRequestCommitObject(full, head) }, nil),
	})
}

// pullRequestCommitObject is a pull request's commit at head.
func (f *Fake) pullRequestCommitObject(full, head string) *graphQLObject {
	return objectOf("PullRequestCommit", fields{"commit": object(func() *graphQLObject { return f.commitObject(full, head) })})
}

func stringArgument(arguments map[string]any, name string) string {
	text, _ := arguments[name].(string)
	return text
}

// intArgument is the argument name as an integer: a variable's JSON number or the document's
// own.
func intArgument(arguments map[string]any, name string) (int, bool) {
	number, ok := arguments[name].(float64)
	if !ok || number != float64(int(number)) {
		return 0, false
	}
	return int(number), true
}
