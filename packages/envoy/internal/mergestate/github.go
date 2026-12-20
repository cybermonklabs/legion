package mergestate

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// QueryChunk is how many pull requests one GraphQL query reads, each under an alias of its own.
// It is the Legion daemon's baseReadChunk (packages/daemon/internal/daemon/merge_state_query.go):
// on cybermonklabs/legion's open pull requests GitHub answered 100 per page with a 502 after about
// 11 seconds, and computing `mergeable` for many at once is what costs.
const QueryChunk = 5

// GitHub reads the merge state of some pull requests of one repository, at most QueryChunk of
// them, and answers each it could read by number. A number missing from the answer was not read.
type GitHub interface {
	MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error)
}

// pullFields are the fields one alias reads.
const pullFields = "number state headRefOid baseRefName mergeable"

// Query is the GraphQL query of numbers in one repository, with the variables owner and name: one
// alias for each, p<number>. Each number must be decimal digits (CheckNumbers).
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

// ParseAnswer maps a GraphQL answer to an answer per number. An alias GitHub refused or
// answered null is left out, so its pull request is not read; a refusal of the whole query is an
// error.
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
		return nil, fmt.Errorf("GitHub refused the merge-state query for %s/%s: %s", owner, repo, strings.Join(texts, "; "))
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

// validNumber accepts the canonical positive decimal spelling of GitHub's GraphQL Int.
func validNumber(number string) bool {
	if number == "" || number[0] < '1' || number[0] > '9' {
		return false
	}
	_, err := strconv.ParseUint(number, 10, 31)
	return err == nil
}

// CheckNumbers requires one to QueryChunk positive GraphQL Int pull-request numbers.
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
