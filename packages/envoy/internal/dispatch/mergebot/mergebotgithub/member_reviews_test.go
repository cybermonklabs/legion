package mergebotgithub_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const reviewedAt = "2026-01-02T03:04:05Z"

func reviewNode(id int, reviewer, state string) string {
	author := "null"
	if reviewer != "" {
		author = fmt.Sprintf(`{"login":%q}`, reviewer)
	}
	return fmt.Sprintf(`{"databaseId":%d,"state":%q,"submittedAt":%q,"author":%s,"commit":{"oid":"c-%d"}}`, id, state, reviewedAt, author, id)
}

func reviewPage(next bool, nodes ...string) string {
	return fmt.Sprintf(`"latestOpinionatedReviews":{"pageInfo":{"hasNextPage":%t,"endCursor":"c1"},"nodes":[%s]}`, next, strings.Join(nodes, ","))
}

// TestMemberReviewsAnswersOnlyWhatGitHubAnsweredWhole: 101 pull requests take two queries, and one of
// them, with more reviews than a page, a third.
func TestMemberReviewsAnswersOnlyWhatGitHubAnsweredWhole(t *testing.T) {
	const paged, refused, null, open = 2, 3, 4, 101
	lastPage := `{"data":{"repository":{"pullRequest":{` + reviewPage(false, reviewNode(21, "bob", "APPROVED")) + `}}}}`
	var asked []int
	reads := mergebotgithub.New(listClient(t, 42, func(w http.ResponseWriter, r *http.Request) {
		var body listQuery
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !strings.Contains(body.Query, "latestOpinionatedReviews(first:20,writersOnly:true") {
			t.Errorf("query = %+v, %v", body, err)
		}
		if body.Variables["cursor"] == "c1" {
			asked = append(asked, 1)
			_, _ = fmt.Fprint(w, lastPage)
			return
		}
		var pulls, errs []string
		for i := 0; ; i++ {
			number, named := body.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !named {
				break
			}
			switch n := int(number); n {
			case refused:
				pulls = append(pulls, fmt.Sprintf(`"p%d":null`, i))
				errs = append(errs, fmt.Sprintf(`{"type":"NOT_FOUND","path":["repository","p%d"],"message":"no such pull request"}`, i))
			case null:
				pulls = append(pulls, fmt.Sprintf(`"p%d":null`, i))
			default:
				nodes := []string{reviewNode(10*n, "alice", "APPROVED")}
				if n == 1 {
					nodes = append(nodes, reviewNode(11, "carol", "CHANGES_REQUESTED"), reviewNode(12, "dave", "DISMISSED"), reviewNode(13, "", "APPROVED"))
				}
				pulls = append(pulls, fmt.Sprintf(`"p%d":{"number":%d,"headRefOid":"head-%d",%s}`, i, n, n, reviewPage(n == paged, nodes...)))
			}
		}
		asked = append(asked, len(pulls))
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{%s}},"errors":[%s]}`, strings.Join(pulls, ","), strings.Join(errs, ","))
	}))
	numbers := make([]int, open)
	for i := range numbers {
		numbers[i] = i + 1
	}
	now, err := reads.MemberReviews(t.Context(), "acme/widgets", numbers)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(asked) != "[100 1 1]" {
		t.Errorf("the queries asked for %v pull requests, want [100 1 1]", asked)
	}
	if _, answered := now[refused]; answered || len(now) != open-2 {
		t.Errorf("%d pull requests are answered, #%d among them: %t; want all but #%d and #%d", len(now), refused, answered, refused, null)
	}
	at, err := time.Parse(time.RFC3339, reviewedAt)
	if err != nil {
		t.Fatal(err)
	}
	approval := func(id int, reviewer string) mergewindow.Approval {
		return mergewindow.Approval{Reviewer: reviewer, Commit: fmt.Sprintf("c-%d", id), ReviewID: int64(id), At: at}
	}
	for number, want := range map[int]mergebot.MemberReviews{
		1:     {Head: "head-1", Approvals: []mergewindow.Approval{approval(10, "alice")}, ChangesRequested: true},
		paged: {Head: "head-2", Approvals: []mergewindow.Approval{approval(20, "alice"), approval(21, "bob")}},
		open:  {Head: "head-101", Approvals: []mergewindow.Approval{approval(1010, "alice")}},
	} {
		if got := now[number]; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("#%d is answered as %+v, want %+v", number, got, want)
		}
	}

	lastPage = `{"data":{"repository":{"pullRequest":null}}}`
	if now, err = reads.MemberReviews(t.Context(), "acme/widgets", []int{1, paged}); err != nil {
		t.Fatal(err)
	}
	if _, answered := now[paged]; answered || len(now) != 1 {
		t.Errorf("a pull request whose second page did not come is answered: %+v", now)
	}

	lastPage = `{"data":null,"errors":[{"type":"INTERNAL","message":"Something went wrong"}]}`
	if now, err = reads.MemberReviews(t.Context(), "acme/widgets", []int{1, paged}); err == nil {
		t.Errorf("a query that failed answers %+v", now)
	}
}
