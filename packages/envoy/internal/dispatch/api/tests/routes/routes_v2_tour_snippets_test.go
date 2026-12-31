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
	var stored string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select concat_ws(', ',
		(select visibility from github_repository_visibility where repository = $1),
		(select string_agg(subject || ' ' || granted, ', ' order by subject) from github_reader_proofs where repository = $1))`, apitest.TourSealedRepository).Scan(&stored); err != nil {
		t.Fatalf("read the stored authority: %v", err)
	}
	if want := "PRIVATE, tour-subject-github-granted true, tour-subject-github-refused false"; stored != want {
		t.Errorf("the stored visibility and proofs are %q, want %q", stored, want)
	}
}
