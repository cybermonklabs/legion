package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const QueryChunk = 5

// ErrNoPullRequest is GitHub's NOT_FOUND for the pull request of a number: the repository has no
// such pull request. Only a webhook that owes the record a read (a pull request opened with that
// number), a new session or a listener's first scan changes it, so the record waits for one of them,
// and at most a day (AwaitsPullRequest). A pull request left out of an answer for any other cause is
// read again after LadderWait.
var ErrNoPullRequest = errors.New("GitHub answers no such pull request")

// ErrNoRepository is GitHub's NOT_FOUND for the repository a merge-state query names: the token
// cannot see it, as when the repository was removed from the installation or deleted after the
// token was minted. An answer with no repository for any other cause is a plain error.
var ErrNoRepository = errors.New("GitHub answers no such repository")

type GitHub interface {
	MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error)
}

const pullFields = "number state headRefOid baseRefName mergeable"

func Query(numbers []string) string {
	var b strings.Builder
	b.WriteString("query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {")
	for _, n := range numbers {
		fmt.Fprintf(&b, " p%s: pullRequest(number: %s) { %s }", n, n, pullFields)
	}
	b.WriteString(" } }")
	return b.String()
}

type graphQLPull struct {
	Number      int    `json:"number"`
	State       string `json:"state"`
	HeadRefOid  string `json:"headRefOid"`
	BaseRefName string `json:"baseRefName"`
	Mergeable   string `json:"mergeable"`
}

type graphQLAnswer struct {
	Data struct {
		Repository map[string]*graphQLPull `json:"repository"`
	} `json:"data"`
	Errors []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Path    []any  `json:"path"`
	} `json:"errors"`
}

func ParseAnswer(owner, repo string, numbers []string, body []byte) (map[string]Answer, error) {
	var answer graphQLAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("decode the merge-state answer for %s/%s: %w", owner, repo, err)
	}
	if answer.Data.Repository == nil {
		var texts []string
		missing := false
		for _, e := range answer.Errors {
			texts = append(texts, e.Message)
			missing = missing || e.Type == "NOT_FOUND" && len(e.Path) == 1 && e.Path[0] == "repository"
		}
		err := fmt.Errorf("GitHub refused the merge-state query for %s/%s: %s", owner, repo, strings.Join(texts, "; "))
		if missing {
			err = fmt.Errorf("%w: %w", ErrNoRepository, err)
		}
		return nil, err
	}
	notFound := map[string]bool{}
	for _, e := range answer.Errors {
		if alias, ok := pathAlias(e.Path); ok && e.Type == "NOT_FOUND" {
			notFound[alias] = true
		}
	}
	out := map[string]Answer{}
	for _, n := range numbers {
		pull := answer.Data.Repository["p"+n]
		if pull == nil && notFound["p"+n] {
			out[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, NotFound: true}
			continue
		}
		if pull == nil || strconv.Itoa(pull.Number) != n || pull.HeadRefOid == "" || pull.State == "" {
			continue
		}
		out[n] = Answer{
			PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n},
			State:       pull.State,
			Head:        pull.HeadRefOid,
			Base:        pull.BaseRefName,
			Mergeable:   pull.Mergeable,
		}
	}
	return out, nil
}

func pathAlias(path []any) (string, bool) {
	if len(path) != 2 || path[0] != "repository" {
		return "", false
	}
	alias, ok := path[1].(string)
	return alias, ok
}

func validNumber(number string) bool {
	if number == "" || number[0] < '1' || number[0] > '9' {
		return false
	}
	_, err := strconv.ParseUint(number, 10, 31)
	return err == nil
}

func CheckNumbers(numbers []string) error {
	if len(numbers) == 0 || len(numbers) > QueryChunk {
		return fmt.Errorf("a merge-state query reads 1 to %d pull requests, not %d", QueryChunk, len(numbers))
	}
	for _, n := range numbers {
		if !validNumber(n) {
			return fmt.Errorf("pull request number %q is not a positive GraphQL Int", n)
		}
	}
	return nil
}
