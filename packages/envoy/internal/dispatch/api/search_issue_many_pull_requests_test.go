package api

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// umbrellaProject holds an issue linked to forty pull requests whose titles all begin
// `fix(dispatch):`, as an umbrella issue's do, and twelve short comments that each hold `fix` and
// `dispatch` once.
const umbrellaProject = "RUMB"

// umbrellaFixture is umbrellaProject: the umbrella issue's key and the comments' ids.
type umbrellaFixture struct {
	handler  http.Handler
	issue    string
	comments []string
}

// umbrellaOldestTitle is the umbrella issue's oldest pull request's title, whose words no other
// title holds.
const umbrellaOldestTitle = "fix(dispatch): the ledger reconciles orphaned webhook deliveries after a restart"

// seedUmbrella writes umbrellaProject. The umbrella issue's title holds neither `fix` nor
// `dispatch`, so its own words do not find it for them.
func seedUmbrella(t *testing.T) umbrellaFixture {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	f := umbrellaFixture{handler: handler}
	f.issue = createInteractionIssue(t, handler, umbrellaProject, "Harden the release train", "").Key
	nouns := []string{"retry", "cursor", "lease", "queue", "budget", "ticket", "cache", "token", "socket", "badge"}
	verbs := []string{"keeps", "drops", "checks", "names"}
	for n := range 40 {
		title := fmt.Sprintf("fix(dispatch): the %s handler %s its %s", nouns[n%len(nouns)], verbs[n/len(nouns)], nouns[(n+3)%len(nouns)])
		if n == 0 {
			title = umbrellaOldestTitle
		}
		number := 20000 + n
		seedExec(t, database, fmt.Sprintf("pull request %d", number), `
			insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, url)
			values ('acme/legion', $1, $2, 'merged', $3, $4, $5)`,
			number, fmt.Sprintf("%040d", number), f.issue, title, fmt.Sprintf("https://github.com/acme/legion/pull/%d", number))
	}
	for n := range 12 {
		commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
			map[string]any{"body": fmt.Sprintf("Fix the dispatch step %d.", n+1)}, "bob")
		if commented.Code != http.StatusCreated {
			t.Fatalf("comment %d: status=%d body=%s", n+1, commented.Code, commented.Body.String())
		}
		f.comments = append(f.comments, decodeBody[struct {
			ID string `json:"id"`
		}](t, commented).ID)
	}
	return f
}

// search answers q in umbrellaProject with keywords only, and answers the umbrella issue's place
// among the results, or -1.
func (f umbrellaFixture) search(t *testing.T, q string) (int, displaymodel.SearchResponse) {
	t.Helper()
	body := searchResponse(t, f.handler, url.Values{"q": {q}, "project": {umbrellaProject}, "keywords_only": {"true"}}.Encode())
	for place, result := range body.Results {
		if result.Kind == "issue" && result.ID == f.issue {
			return place, body
		}
	}
	return -1, body
}

// An issue linked to many pull requests whose titles repeat the same words is not ranked above the
// short comments that hold each of those words once: its lines write each word once, so `fix` and
// `dispatch` count once in its row however many titles hold them, and its long text is weighed as
// long.
//
// Negative control: at cc7ab7fe, whose lines write each title whole, the umbrella issue ranks first
// for `fix` and for `dispatch`, ahead of every comment.
func TestAnIssueLinkedToManyPullRequestsIsNotRankedFirstForTheirCommonWords(t *testing.T) {
	t.Parallel()
	f := seedUmbrella(t)
	for _, q := range []string{"fix", "dispatch", "fix dispatch"} {
		place, body := f.search(t, q)
		if place >= 0 && place < len(f.comments) {
			t.Errorf("q=%q answers %v: the umbrella issue %s at place %d, ahead of a comment that holds each word once",
				q, slashWordsResultIDs(body), f.issue, place+1)
		}
	}
}

// The umbrella issue's oldest pull request's own title words find the issue first, though forty
// newer pull requests are linked to it: no count drops a pull request from the lines.
//
// Negative control: at 8a97005a, whose issue row holds no pull request, the query answers nothing;
// a cap of the newest pull requests drops this one.
func TestAnUmbrellaIssueIsFoundByItsOldestPullRequestsTitle(t *testing.T) {
	t.Parallel()
	f := seedUmbrella(t)
	if place, body := f.search(t, "ledger reconciles orphaned webhook deliveries"); place != 0 {
		t.Errorf("the oldest pull request's title answers %v; want the umbrella issue %s first", slashWordsResultIDs(body), f.issue)
	}
}
