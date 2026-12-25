package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func branchServer(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: handler})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return client
}

func TestBranchReadsTheExactRefOfTheBranch(t *testing.T) {
	var seen []string
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.EscapedPath()+" "+r.Header.Get("Authorization")+" "+r.Header.Get("Accept"))
		fmt.Fprintf(w, `{"ref":"refs/heads/infra-391/architecture","node_id":"REF_x","object":{"sha":%q,"type":"commit"}}`, mainCommit)
	})

	sha, err := client.Branch(context.Background(), "ghs_installation", "legion", "arch", "infra-391/architecture")
	if err != nil || sha != mainCommit {
		t.Fatalf("Branch = %q, %v; want %q", sha, err, mainCommit)
	}
	want := []string{"GET /repos/legion/arch/git/ref/heads/infra-391%2Farchitecture Bearer ghs_installation application/vnd.github+json"}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("GitHub saw %q, want %q", seen, want)
	}
}

func TestBranchRulesetRequiresTheRequestedBranchRevision(t *testing.T) {
	t.Parallel()
	const good = `{"id":71,"target":"branch","updated_at":"2026-09-03T12:03:00Z","rules":[]}`
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"empty rules", good, true},
		{"wrong id", strings.Replace(good, `71`, `72`, 1), false},
		{"tag target", strings.Replace(good, `"branch"`, `"tag"`, 1), false},
		{"no revision", strings.Replace(good, `"updated_at":"2026-09-03T12:03:00Z",`, ``, 1), false},
		{"nil rules", strings.Replace(good, `[]`, `null`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/rulesets/71" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, tc.body)
			})
			got, err := client.BranchRuleset(t.Context(), "ghs_installation", "acme", "widgets", 71)
			if (err == nil) != tc.valid {
				t.Fatalf("BranchRuleset returned %+v, %v; want success = %t", got, err, tc.valid)
			}
		})
	}
}

func TestBranchMissingIsErrNoBranch(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			})
			sha, err := client.Branch(context.Background(), "ghs_installation", "legion", "arch", "main~1")
			if !errors.Is(err, ErrNoBranch) || !strings.Contains(err.Error(), "main~1 on legion/arch") {
				t.Fatalf("Branch answered %d: err=%v, want ErrNoBranch naming main~1 on legion/arch", status, err)
			}
			if sha != "" {
				t.Fatalf("Branch answered %d: sha=%q, want none", status, sha)
			}
		})
	}
}

func TestBranchRefusesAnAnswerForAnotherRef(t *testing.T) {
	for _, tc := range []struct{ name, branch, body string }{
		{"another branch", "infra-391", `{"ref":"refs/heads/infra-391/architecture","object":{"sha":"` + mainCommit + `","type":"commit"}}`},
		{"a tag", "main", `{"ref":"refs/tags/main","object":{"sha":"` + mainCommit + `","type":"tag"}}`},
		{"no sha", "main", `{"ref":"refs/heads/main","object":{"sha":"c0ffee","type":"commit"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := tc.branch
			client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, tc.body)
			})
			sha, err := client.Branch(context.Background(), "ghs_installation", "legion", "arch", branch)
			if !errors.Is(err, ErrNoBranch) || !strings.Contains(err.Error(), branch+" on legion/arch") {
				t.Fatalf("Branch = %q, %v; want ErrNoBranch naming %s on legion/arch", sha, err, branch)
			}
			if sha != "" {
				t.Fatalf("Branch = %q, want no SHA", sha)
			}
		})
	}
}

func TestBranchOtherFailures(t *testing.T) {
	client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	_, err := client.Branch(context.Background(), "ghs_installation", "legion", "arch", "main")
	if err == nil || errors.Is(err, ErrNoBranch) || !strings.Contains(err.Error(), "/repos/legion/arch/git/ref/heads/main: status 502") {
		t.Fatalf("Branch on a 502: err=%v, want a failed read naming the target and status", err)
	}

	var none *Client
	if _, err := none.Branch(context.Background(), "ghs_installation", "legion", "arch", "main"); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("Branch without a client: err=%v, want ErrNoAppKey", err)
	}
}

// A SHA-256 repository names its commits and trees by 64 digits, and each read of the App that
// holds GitHub's answer to a whole commit takes one: a branch's head (Branch), a ref's commit
// (Ref), a commit's root tree (CommitTree) and parent (GitCommit), a check run's head (CheckRun)
// and the commit a squash merge made (SquashMergePullRequest). A ref's commit or a parent of 63
// digits is still refused.
func TestTheAppReadsTakeASHA256CommitSHA(t *testing.T) {
	const (
		head   = "4a6c0d2b9e8f71356b0a2c4e6f8d1a3b5c7e9f0a2b4c6d8e0f1a3b5c7d9e1f23"
		parent = "5b7d1e3c0f9a82467c1b3d5f7a9e2b4c6d8f0a1b3c5d7e9f1a2b4c6d8e0f2a34"
		tree   = "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
	)
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/repos/legion/arch/git/ref/heads/main":
			fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, head)
		case "/repos/legion/arch/commits/main":
			fmt.Fprint(w, head)
		case "/repos/legion/arch/commits/short":
			fmt.Fprint(w, head[:63])
		case "/repos/legion/arch/git/commits/" + head:
			fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q},"parents":[{"sha":%q}]}`, head, tree, parent)
		case "/repos/legion/arch/git/commits/" + parent:
			fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q},"parents":[{"sha":%q}]}`, parent, tree, head[:63])
		case "/repos/legion/arch/check-runs/7":
			fmt.Fprintf(w, `{"id":7,"name":"ci","head_sha":%q,"app":{"id":15368}}`, head)
		case "/repos/legion/arch/pulls/9/merge":
			fmt.Fprintf(w, `{"sha":%q,"merged":true,"message":"Pull Request successfully merged"}`, parent)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	})
	ctx := context.Background()
	for _, read := range []struct {
		name string
		read func() (string, error)
		want string
	}{
		{"Branch", func() (string, error) { return client.Branch(ctx, "ghs_installation", "legion", "arch", "main") }, head},
		{"Ref", func() (string, error) { return client.Ref(ctx, "ghs_installation", "legion", "arch", "main") }, head},
		{"CommitTree", func() (string, error) { return client.CommitTree(ctx, "ghs_installation", "legion", "arch", head) }, tree},
		{"GitCommit", func() (string, error) {
			commit, err := client.GitCommit(ctx, "ghs_installation", "legion", "arch", head)
			return strings.Join(commit.Parents, " "), err
		}, parent},
		{"CheckRun", func() (string, error) {
			run, err := client.CheckRun(ctx, "ghs_installation", "legion", "arch", 7)
			return run.HeadSHA, err
		}, head},
		{"SquashMergePullRequest", func() (string, error) {
			return client.SquashMergePullRequest(ctx, "ghs_installation", "legion", "arch", 9, head, "")
		}, parent},
	} {
		if got, err := read.read(); err != nil || got != read.want {
			t.Errorf("%s at a SHA-256 repository = %q, %v; want %s", read.name, got, err, read.want)
		}
	}
	if sha, err := client.Ref(ctx, "ghs_installation", "legion", "arch", "short"); err == nil {
		t.Errorf("Ref of a 63-digit answer = %q, want an error", sha)
	}
	if commit, err := client.GitCommit(ctx, "ghs_installation", "legion", "arch", parent); err == nil {
		t.Errorf("GitCommit of a commit whose parent has 63 digits = %+v, want an error", commit)
	}
}
