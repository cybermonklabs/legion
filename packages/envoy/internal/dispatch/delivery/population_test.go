package delivery

import (
	"errors"
	"testing"
	"time"
)

func testSettings() DeliverySettings {
	return DeliverySettings{
		DeployRepo:        "acme/widgets",
		PopulationAuthors: []string{"octocat", "octocat-agent", "octocat-agent[bot]"},
		ExcludedRepos:     []string{"acme/dojo", "acme/widgets-smoke"},
	}
}

// GitHub spells a pull request's repository as the repository does, and the settings hold the
// deploy repository in lower case.
func TestIsTaskPRReadsTheDeployRepositoryInAnyCase(t *testing.T) {
	t.Parallel()
	if got, err := IsTaskPR("Acme/Widgets", 7, []string{"task"}, testSettings()); err != nil || !got {
		t.Errorf("IsTaskPR of a task pull request of Acme/Widgets = %t, %v; want true", got, err)
	}
}

func TestIsPopulationPR(t *testing.T) {
	t.Parallel()
	settings := testSettings()
	inWindow := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		pr      RawPullRequest
		want    bool
		wantErr bool
	}{
		{
			name: "excluded repo wins even for a population author",
			pr: RawPullRequest{
				Repo: "acme/dojo", Author: "octocat", MergedAt: inWindow,
			},
			want: false,
		},
		{
			name: "author not in the list",
			pr: RawPullRequest{
				Repo: "acme/widgets", Author: "someone-else", MergedAt: inWindow,
			},
			want: false,
		},
		{
			name: "deploy-repo PR with task label is excluded",
			pr: RawPullRequest{
				Repo: "acme/widgets", Author: "octocat", MergedAt: inWindow,
				Labels: []string{"task"},
			},
			want: false,
		},
		{
			name: "deploy-repo PR with non-task label is included",
			pr: RawPullRequest{
				Repo: "acme/widgets", Author: "octocat", MergedAt: inWindow,
				Labels: []string{"non-task"},
			},
			want: true,
		},
		{
			name: "deploy-repo PR with neither label propagates the error",
			pr: RawPullRequest{
				Repo: "acme/widgets", Author: "octocat", MergedAt: inWindow,
				Labels: nil,
			},
			wantErr: true,
		},
		{
			name: "non-deploy-repo PR by a population author is never excluded as a task PR",
			pr: RawPullRequest{
				Repo: "acme/other", Author: "octocat", MergedAt: inWindow,
				Labels: nil,
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := IsPopulationPR(tt.pr, settings)
			if tt.wantErr {
				if !errors.Is(err, errUnclassifiedPullRequest) {
					t.Fatalf("error = %v, want errUnclassifiedPullRequest", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("IsPopulationPR() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsRework(t *testing.T) {
	t.Parallel()
	tests := []struct {
		title string
		want  bool
	}{
		{"fix #42", true},
		{"Fix #42", true},
		{"FIX #42", true},
		{"revert #42", true},
		{"hotfix #42", true},
		{"prefix something", false},
		{"feat: add widget", false},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			if got := IsRework(tt.title); got != tt.want {
				t.Errorf("IsRework(%q) = %v, want %v", tt.title, got, tt.want)
			}
		})
	}
}

func TestRevertKind(t *testing.T) {
	t.Parallel()
	tests := []struct {
		title string
		want  string
	}{
		{"Revert #42", "revert"},
		{"Fix #42", "fix"},
		{"Hotfix #42", "fix"},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			if got := RevertKind(tt.title); got != tt.want {
				t.Errorf("RevertKind(%q) = %q, want %q", tt.title, got, tt.want)
			}
		})
	}
}
