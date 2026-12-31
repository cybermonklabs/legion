package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
	want := []string{"GET /repos/legion/arch/git/ref/heads/infra-391/architecture Bearer ghs_installation application/vnd.github+json"}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("GitHub saw %q, want %q", seen, want)
	}
}

func TestBranchEscapesEachSegmentAndKeepsTheSlashes(t *testing.T) {
	var seen []string
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.EscapedPath())
		branch := strings.TrimPrefix(r.URL.Path, "/repos/legion/arch/git/ref/heads/")
		fmt.Fprintf(w, `{"ref":"refs/heads/%s","object":{"sha":%q,"type":"commit"}}`, branch, mainCommit)
	})
	const branch = "team/c#d/ü"
	if sha, err := client.Branch(context.Background(), "ghs_installation", "legion", "arch", branch); err != nil || sha != mainCommit {
		t.Fatalf("Branch(%q) = %q, %v; want %q", branch, sha, err, mainCommit)
	}
	if len(seen) != 1 {
		t.Fatalf("GitHub saw %q, want one read", seen)
	}
	segments := strings.Split(strings.TrimPrefix(seen[0], "/repos/legion/arch/git/ref/heads/"), "/")
	var decoded []string
	for _, segment := range segments {
		if strings.Contains(strings.ToLower(segment), "%2f") {
			t.Fatalf("GitHub saw %q: a segment carries an encoded slash, which the broker's airlock refuses", seen[0])
		}
		plain, err := url.PathUnescape(segment)
		if err != nil {
			t.Fatalf("GitHub saw %q: segment %q does not unescape: %v", seen[0], segment, err)
		}
		decoded = append(decoded, plain)
	}
	if got := strings.Join(decoded, "/"); got != branch {
		t.Fatalf("GitHub saw %q, which names branch %q, want %q", seen[0], got, branch)
	}
}

func TestBranchRefusesANameGitForbidsWithoutARead(t *testing.T) {
	for _, branch := range []string{"", "/main", "main/", "a//b", "../pulls", "a/../b", "a/./b", ".hidden", "a/.hidden"} {
		t.Run(branch, func(t *testing.T) {
			var seen []string
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				seen = append(seen, r.URL.EscapedPath())
				http.NotFound(w, r)
			})
			sha, err := client.Branch(context.Background(), "ghs_installation", "legion", "arch", branch)
			if !errors.Is(err, ErrNoBranch) || sha != "" {
				t.Fatalf("Branch(%q) = %q, %v; want ErrNoBranch", branch, sha, err)
			}
			if len(seen) != 0 {
				t.Fatalf("Branch(%q) sent %q, want no request", branch, seen)
			}
		})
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

func TestClassicBranchProtectionReadsWhetherAClassicRuleApplies(t *testing.T) {
	t.Parallel()
	const rulesetsAlone = `{"name":"release/1","protected":true,"protection":{"enabled":false,"required_status_checks":{"enforcement_level":"off","contexts":[],"checks":[]}}}`
	for _, tc := range []struct {
		name, body       string
		protected, valid bool
	}{
		{"rulesets alone", rulesetsAlone, false, true},
		{"a classic rule", strings.Replace(rulesetsAlone, `"enabled":false`, `"enabled":true`, 1), true, true},
		{"an unprotected branch", strings.Replace(rulesetsAlone, `"protected":true`, `"protected":false`, 1), false, true},
		{"another branch", strings.Replace(rulesetsAlone, `"release/1"`, `"main"`, 1), false, false},
		{"no protection object", `{"name":"release/1","protected":true}`, false, false},
		{"no enabled field", strings.Replace(rulesetsAlone, `"enabled":false,`, ``, 1), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.EscapedPath() != "/repos/acme/widgets/branches/release%2F1" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, tc.body)
			})
			got, err := client.ClassicBranchProtection(t.Context(), "ghs_installation", "acme", "widgets", "release/1")
			if (err == nil) != tc.valid || got != tc.protected {
				t.Fatalf("ClassicBranchProtection = %t, %v; want %t and success = %t", got, err, tc.protected, tc.valid)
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
