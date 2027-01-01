//go:build testhooks

package routes_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github/githubtest"
)

func TestEachMemberOfTheSnippetPairReadsThePrivateRepositoryAsItsOwnGitHubTokenAllows(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	var answers []github.GitHubSnippetAnswerForTest
	for _, step := range testserver.TourSteps() {
		if !strings.HasPrefix(step.Name, apitest.TourSealedStep) {
			continue
		}
		reading, request := step.SetupMethod(t, tour)
		response := reading.Send(t, reading.StepRoute(t, step), request, "")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: answered %d %s, want 200", step.NameMethod(), response.Code, response.Body)
		}
		answers = append(answers, apitest.DecodeBody[github.GitHubSnippetAnswerForTest](t, response))
	}
	if len(answers) != 2 || answers[0].Snippet == nil || !slices.Equal(answers[0].Snippet.Lines, []string{"package sealed", ""}) || answers[1].Snippet != nil {
		t.Fatalf("the granted member and then the refused one read %+v, want the private file's two lines and then no snippet", answers)
	}
	stored := githubtest.StoredAuthority(t, tour.Database.Pool, apitest.TourSealedRepository)
	if want := "PRIVATE, tour-subject-github-granted true, tour-subject-github-refused false"; stored != want {
		t.Errorf("the stored visibility and proofs are %q, want %q", stored, want)
	}
}
