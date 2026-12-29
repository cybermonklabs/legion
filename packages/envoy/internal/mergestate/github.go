package mergestate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// QueryChunk is the most pull requests that one query reads. GitHub ends a query after 10 seconds,
// and 200 merge states that it must compute take it 7 to 9.
const QueryChunk = 100

// GitHub reads the merge states of pull requests that one installation of the App covers, and asks
// with no other installation's token.
type GitHub interface {
	MergeStates(ctx context.Context, installation int64, pulls []PullRequest) (Read, error)
}

// Read is what one query gave. Sent, whether a request went to GitHub, and Took hold beside an error
// too. Took is GitHub's time alone, without the wait for a token or for the installation's slot.
type Read struct {
	Answers map[PullRequest]Answer
	Sent    bool
	Took    time.Duration
}

// HeldError is a rate limit that holds an installation for Wait more.
type HeldError struct {
	Wait time.Duration
	Err  error
}

// Error is the rate limit's own text.
func (e *HeldError) Error() string { return e.Err.Error() }

// Unwrap answers the rate limit.
func (e *HeldError) Unwrap() error { return e.Err }

const pullFields = "number state headRefOid baseRefName mergeable"

type repository struct{ owner, name string }

func (p PullRequest) repository() repository { return repository{p.Owner, p.Repo} }

func byRepository(pulls []PullRequest) ([]repository, map[repository]int) {
	var repositories []repository
	index := map[repository]int{}
	for _, p := range pulls {
		if _, seen := index[p.repository()]; !seen {
			index[p.repository()] = len(repositories)
			repositories = append(repositories, p.repository())
		}
	}
	return repositories, index
}

// Query is the text and the variables of the query that reads pulls: repository i, in the order of
// its first pull request, at the alias r<i>, and each of its pull requests at p<number>.
func Query(pulls []PullRequest) (query string, variables map[string]any) {
	repositories, index := byRepository(pulls)
	fields := make([]strings.Builder, len(repositories))
	for _, p := range pulls {
		fmt.Fprintf(&fields[index[p.repository()]], " p%s: pullRequest(number: %s) { %s }", p.Number, p.Number, pullFields)
	}
	declared := make([]string, len(repositories))
	variables = make(map[string]any, 2*len(repositories))
	var body strings.Builder
	for i, r := range repositories {
		declared[i] = fmt.Sprintf("$o%d: String!, $n%d: String!", i, i)
		variables[fmt.Sprintf("o%d", i)], variables[fmt.Sprintf("n%d", i)] = r.owner, r.name
		fmt.Fprintf(&body, " r%d: repository(owner: $o%d, name: $n%d) {%s }", i, i, i, fields[i].String())
	}
	return "query(" + strings.Join(declared, ", ") + ") {" + body.String() + " }", variables
}

type graphQLPull struct {
	Number      int    `json:"number"`
	State       string `json:"state"`
	HeadRefOid  string `json:"headRefOid"`
	BaseRefName string `json:"baseRefName"`
	Mergeable   string `json:"mergeable"`
}

type graphQLAnswer struct {
	Data   map[string]map[string]*graphQLPull `json:"data"`
	Errors []graphQLError                     `json:"errors"`
}

type graphQLError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

func (e graphQLError) names(alias ...string) bool {
	for i, step := range e.Path[:min(len(e.Path), len(alias))] {
		if step != alias[i] {
			return false
		}
	}
	return true
}

// ParseAnswer reads GitHub's answer to Query(pulls). Each of pulls has an answer, with an Err where
// GitHub gave none for it alone. An error means that GitHub read none of them, and not because each
// of them does not exist.
func ParseAnswer(pulls []PullRequest, body []byte) (map[PullRequest]Answer, error) {
	var answer graphQLAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("decode the merge-state answer: %w", err)
	}
	if answer.Data == nil {
		return nil, fmt.Errorf("GitHub refused the merge-state query: %s", messages(answer.Errors))
	}
	_, index := byRepository(pulls)
	out := make(map[PullRequest]Answer, len(pulls))
	read := false
	var refused error
	for _, p := range pulls {
		inQuery, inRepository := fmt.Sprintf("r%d", index[p.repository()]), "p"+p.Number
		pull := answer.Data[inQuery][inRepository]
		if pull == nil || strconv.Itoa(pull.Number) != p.Number || pull.HeadRefOid == "" || pull.State == "" {
			var named []graphQLError
			for _, e := range answer.Errors {
				if e.names(inQuery, inRepository) {
					named = append(named, e)
				}
			}
			err := errors.New("GitHub answered no merge state: " + messages(named))
			if len(named) == 0 || slices.ContainsFunc(named, func(e graphQLError) bool { return e.Type != "NOT_FOUND" }) {
				refused = cmp.Or(refused, err)
			}
			out[p] = Answer{PullRequest: p, Err: err}
			continue
		}
		read = true
		out[p] = Answer{
			PullRequest: p,
			State:       pull.State,
			Head:        pull.HeadRefOid,
			Base:        pull.BaseRefName,
			Mergeable:   pull.Mergeable,
		}
	}
	if !read && refused != nil {
		return nil, fmt.Errorf("none of %d pull requests was read: %w", len(pulls), refused)
	}
	return out, nil
}

func messages(errs []graphQLError) string {
	if len(errs) == 0 {
		return "it gave no reason"
	}
	texts := make([]string, len(errs))
	for i, e := range errs {
		texts[i] = e.Message
	}
	return strings.Join(texts, "; ")
}

func validNumber(number string) bool {
	if number == "" || number[0] < '1' || number[0] > '9' {
		return false
	}
	_, err := strconv.ParseUint(number, 10, 31)
	return err == nil
}

// CheckPulls refuses a set that Query cannot ask for: none, more than QueryChunk, or a number that
// is not a positive GraphQL Int.
func CheckPulls(pulls []PullRequest) error {
	if len(pulls) == 0 || len(pulls) > QueryChunk {
		return fmt.Errorf("a merge-state query reads 1 to %d pull requests, not %d", QueryChunk, len(pulls))
	}
	for _, p := range pulls {
		if !validNumber(p.Number) {
			return fmt.Errorf("pull request number %q is not a positive GraphQL Int", p.Number)
		}
	}
	return nil
}
