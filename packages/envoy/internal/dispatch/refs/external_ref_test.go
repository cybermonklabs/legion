package refs

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestParseExternalRepoReadsARepositoryAsDispatchStoresIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw, want string
	}{
		{raw: "acme/widgets", want: "acme/widgets"},
		{raw: "Acme/Widgets.git", want: "acme/widgets"},
		{raw: " acme/x"},
		{raw: "acme/x "},
		{raw: "acme/x\t"},
		{raw: "acme/x\u00a0", want: "acme/x"},
		{raw: "\u00a0acme/x\v", want: "acme/x"},
		{raw: "acme/x.git.git", want: "acme/x.git"},
		{raw: "mona-cat_octo/x", want: "mona-cat_octo/x"},
		{raw: "acme/widgets#5"},
		{raw: "acme/wid gets"},
		{raw: "acme/widgets/extra"},
		{raw: "acme/"},
		{raw: "/widgets"},
		{raw: "acme"},
		{raw: ""},
	} {
		got, ok := ParseExternalRepo(row.raw)
		if ok != (row.want != "") || got != row.want {
			t.Errorf("ParseExternalRepo(%q) = %q, %v; want %q, %v", row.raw, got, ok, row.want, row.want != "")
		}
	}
}

func TestParseExternalRefReadsItsRepositoryAsParseExternalRepoDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		ref, repo, number string
	}{
		{ref: "Acme/Widgets.git#12", repo: "acme/widgets", number: "12"},
		{ref: " acme/widgets#3\n", repo: "acme/widgets", number: "3"},
		{ref: "acme/widgets #3"},
		{ref: "acme/widgets#0"},
		{ref: "acme/widgets#1#2"},
		{ref: "acme/widgets"},
		{ref: "#1"},
	} {
		repo, number, ok := ParseExternalRef(row.ref)
		if ok != (row.repo != "") || repo != row.repo || number != row.number {
			t.Errorf("ParseExternalRef(%q) = %q, %q, %v; want %q, %q, %v", row.ref, repo, number, ok, row.repo, row.number, row.repo != "")
		}
	}
}

func TestParseGitHubRepoHoldsTheStoredFormToGitHubsNames(t *testing.T) {
	t.Parallel()
	for _, row := range githubtest.NameCases(t) {
		owner, name, err := ParseGitHubRepo(row.Raw)
		if row.Refused {
			if !errors.Is(err, ErrNotGitHubRepo) {
				t.Errorf("ParseGitHubRepo(%q) = %q, %q, %v; want ErrNotGitHubRepo", row.Raw, owner, name, err)
			}
		} else if err != nil || owner+"/"+name != row.Raw {
			t.Errorf("ParseGitHubRepo(%q) = %q, %q, %v; want the same repository", row.Raw, owner, name, err)
		}
	}

	hundred := strings.Repeat("a", 100)
	for _, row := range []struct {
		raw, owner, name string
		ruled            bool
	}{
		{raw: "Acme/Widgets.git", owner: "acme", name: "widgets"},
		{raw: "acme/" + hundred + ".git", owner: "acme", name: hundred},
		{raw: "acme/x.git.git", owner: "acme", name: "x.git"},
		{raw: "acme/.git.git", ruled: true},
		{raw: "acme/...git", ruled: true},
		{raw: "-acme/x", ruled: true},
		{raw: " acme/x"},
		{raw: "acme/widgets#5"},
	} {
		owner, name, err := ParseGitHubRepo(row.raw)
		switch {
		case row.owner != "":
			if err != nil || owner != row.owner || name != row.name {
				t.Errorf("ParseGitHubRepo(%q) = %q, %q, %v; want %q, %q", row.raw, owner, name, err, row.owner, row.name)
			}
		case err == nil:
			t.Errorf("ParseGitHubRepo(%q) = %q, %q; want it refused", row.raw, owner, name)
		case errors.Is(err, ErrNotGitHubRepo) != row.ruled:
			t.Errorf("ParseGitHubRepo(%q) refused it with %v; want ErrNotGitHubRepo %v", row.raw, err, row.ruled)
		}
	}
}
