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

// ErrNoPullRequest is an answer that names no pull request of the number asked for: GitHub has no
// such pull request in the repository. Only a webhook that owes the record a read (a pull request
// opened with that number), a new session or a listener's first scan changes it, so the record
// waits for one of them (AwaitsPullRequest).
var ErrNoPullRequest = errors.New("GitHub answers no such pull request")

// ErrNoRepository is a merge-state answer that names no repository: the token cannot see it, as
// when the repository was removed from the installation or deleted after the token was minted.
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
		for _, e := range answer.Errors {
			texts = append(texts, e.Message)
		}
		return nil, fmt.Errorf("%w: GitHub refused the merge-state query for %s/%s: %s", ErrNoRepository, owner, repo, strings.Join(texts, "; "))
	}
	out := map[string]Answer{}
	for _, n := range numbers {
		pull := answer.Data.Repository["p"+n]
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
