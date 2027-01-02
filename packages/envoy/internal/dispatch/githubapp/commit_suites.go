package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// SuitesAsked is one commit of a repository whose check suites a query asks for, from the first one
// after the cursor After, or from the first of all where After is empty.
type SuitesAsked struct {
	Owner, Repo, SHA, After string
}

// CommitSuites is what GitHub answered for one commit. Err is GitHub's error for this commit alone,
// and then the rest says nothing. Known is whether GitHub holds the commit. Next is the cursor of the
// commit's next page, empty after the last one.
type CommitSuites struct {
	Err    error
	Known  bool
	Suites []SuiteState
	Next   string
}

// SuiteState is a check suite as GraphQL gives it: Status and Conclusion in GraphQL's capitals, and
// AppID 0 where GitHub names no App.
type SuiteState struct {
	ID, AppID          int64
	Status, Conclusion string
	UpdatedAt          time.Time
}

// SuitesOfCommits reads one page of 100 check suites of each commit of asked in one GraphQL request,
// and answers GitHub's HTTP status and, in the order of asked, what it says of each commit. token's
// installation must hold every repository that asked names. An answer of 200 that holds no data, or an
// error that names no commit, is an error of the whole query. A query that spends the last point of the
// limit is answered with its data, as StatusContextJSON says.
func (c *Client) SuitesOfCommits(ctx context.Context, token string, asked []SuitesAsked) ([]CommitSuites, int, error) {
	ctx, held := githubreads.Hold(ctx)
	defer held.Keep()
	query, variables, paths := commitSuitesQuery(asked)
	body, status, _, err := c.GraphQL(ctx, token, query, variables)
	if err != nil && !answeredAtLimit(body, status, err) {
		return nil, 0, err
	}
	if status != http.StatusOK {
		return nil, status, nil
	}
	found, decodeErr := commitSuitesIn(body, paths)
	if err != nil {
		if decodeErr != nil || !slices.ContainsFunc(found, func(of CommitSuites) bool { return of.Known }) {
			return nil, 0, err
		}
		held.Drop()
	}
	return found, status, decodeErr
}

var errNoSuitesNamed = errors.New("GitHub's answer says nothing of the commit's check suites")

type commitPath struct{ repo, commit string }

func commitSuitesQuery(asked []SuitesAsked) (query string, variables map[string]string, paths []commitPath) {
	variables, paths = map[string]string{}, make([]commitPath, len(asked))
	var declared []string
	declare := func(name, kind, value string) string {
		variables[name] = value
		declared = append(declared, "$"+name+":"+kind+"!")
		return "$" + name
	}
	type repository struct{ owner, name string }
	var repositories []repository
	commits := map[repository]*strings.Builder{}
	for i, of := range asked {
		in := repository{of.Owner, of.Repo}
		if commits[in] == nil {
			repositories, commits[in] = append(repositories, in), &strings.Builder{}
		}
		number := strconv.Itoa(i)
		page := "first:100"
		if of.After != "" {
			page += ",after:" + declare("a"+number, "String", of.After)
		}
		paths[i] = commitPath{repo: "r" + strconv.Itoa(slices.Index(repositories, in)), commit: "h" + number}
		fmt.Fprintf(commits[in], "h%s:object(oid:%s){... on Commit{checkSuites(%s){nodes{databaseId status conclusion updatedAt app{databaseId}}pageInfo{hasNextPage endCursor}}}}",
			number, declare("h"+number, "GitObjectID", of.SHA), page)
	}
	var body strings.Builder
	for r, in := range repositories {
		number := strconv.Itoa(r)
		fmt.Fprintf(&body, "r%s:repository(owner:%s,name:%s){%s}", number, declare("o"+number, "String", in.owner),
			declare("n"+number, "String", in.name), commits[in])
	}
	return "query(" + strings.Join(declared, ",") + "){" + body.String() + "rateLimit{cost}}", variables, paths
}

func commitSuitesIn(body []byte, paths []commitPath) ([]CommitSuites, error) {
	var answer struct {
		Data   map[string]map[string]json.RawMessage `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Path    []any  `json:"path"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("decode the suites of %d commits: %w", len(paths), ShownErr(err))
	}
	if answer.Data == nil && len(answer.Errors) == 0 {
		return nil, fmt.Errorf("GitHub answered a query for the suites of %d commits with no data", len(paths))
	}
	found := make([]CommitSuites, len(paths))
	for _, failure := range answer.Errors {
		cause, named := fmt.Errorf("GitHub answered %s: %w", failure.Type, ShownErr(errors.New(failure.Message))), false
		for i, path := range paths {
			if len(failure.Path) != 0 && failure.Path[0] == path.repo && (len(failure.Path) == 1 || failure.Path[1] == path.commit) {
				found[i].Err, named = cause, true
			}
		}
		if !named {
			return nil, fmt.Errorf("read the suites of %d commits: %w", len(paths), cause)
		}
	}
	for i, path := range paths {
		at, answered := answer.Data[path.repo][path.commit]
		if found[i].Err != nil || string(at) == "null" {
			continue
		}
		if !answered {
			found[i].Err = errNoSuitesNamed
			continue
		}
		var commit struct {
			CheckSuites *struct {
				Nodes []struct {
					DatabaseID int64     `json:"databaseId"`
					Status     string    `json:"status"`
					Conclusion string    `json:"conclusion"`
					UpdatedAt  time.Time `json:"updatedAt"`
					App        struct {
						DatabaseID int64 `json:"databaseId"`
					} `json:"app"`
				} `json:"nodes"`
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
			} `json:"checkSuites"`
		}
		if err := json.Unmarshal(at, &commit); err != nil {
			return nil, fmt.Errorf("decode the suites of %d commits: %w", len(paths), ShownErr(err))
		}
		if commit.CheckSuites == nil {
			found[i].Err = errNoSuitesNamed
			continue
		}
		found[i].Known = true
		for _, suite := range commit.CheckSuites.Nodes {
			found[i].Suites = append(found[i].Suites, SuiteState{ID: suite.DatabaseID, AppID: suite.App.DatabaseID, Status: suite.Status,
				Conclusion: suite.Conclusion, UpdatedAt: suite.UpdatedAt})
		}
		if page := commit.CheckSuites.PageInfo; page.HasNextPage {
			found[i].Next = page.EndCursor
		}
	}
	return found, nil
}
