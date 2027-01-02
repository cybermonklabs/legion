package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

func TestClassicBranchProtectionReadsABranchWhoseTipHasALongSignedText(t *testing.T) {
	t.Parallel()
	const signedTextBytes = 1_724_755
	line := "* a squashed pull request's message line\n"
	answer, err := json.Marshal(map[string]any{
		"name": "main",
		"commit": map[string]any{
			"sha": mainCommit,
			"commit": map[string]any{
				"message": "Squash a stacked pull request",
				"verification": map[string]any{
					"verified": true, "reason": "valid", "payload": strings.Repeat(line, signedTextBytes/len(line)+1)[:signedTextBytes],
				},
			},
			"parents": []map[string]string{{"sha": strings.Repeat("a", 40)}},
		},
		"protected":  true,
		"protection": map[string]any{"enabled": true, "required_status_checks": map[string]any{"enforcement_level": "non_admins", "contexts": []string{}, "checks": []any{}}},
	})
	if err != nil || len(answer) <= responseLimit {
		t.Fatalf("control: the answer is %d bytes (%v); want GitHub's answer past the %d-byte limit", len(answer), err, responseLimit)
	}
	prefix, suffix := `{"name":"main","commit":{"commit":{"verification":{"payload":"`, `"}}},"protected":true,"protection":{"enabled":true}}`
	for _, tc := range []struct {
		name  string
		write func(w http.ResponseWriter)
		bound bool
	}{
		{"a signed text past the 1 MiB limit", func(w http.ResponseWriter) { _, _ = w.Write(answer) }, false},
		{"an answer past the poll bound", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, prefix)
			chunk := strings.Repeat("x", 1<<20)
			for range PollResponseLimit>>20 + 1 {
				if _, err := io.WriteString(w, chunk); err != nil {
					return
				}
			}
			_, _ = io.WriteString(w, suffix)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.EscapedPath() != "/repos/acme/widgets/branches/main" {
					http.NotFound(w, r)
					return
				}
				tc.write(w)
			})
			protected, err := client.ClassicBranchProtection(t.Context(), "ghs_installation", "acme", "widgets", "main")
			var tooLarge *ResponseTooLargeError
			switch {
			case !tc.bound && (err != nil || !protected):
				t.Fatalf("ClassicBranchProtection = %t, %v; want true", protected, err)
			case tc.bound && (protected || !errors.As(err, &tooLarge) || tooLarge.Limit != PollResponseLimit):
				t.Fatalf("ClassicBranchProtection = %t, %v; want a *ResponseTooLargeError at %d", protected, err, PollResponseLimit)
			}
		})
	}
}

// TestRulesetRefNameMatchesGitHubPatterns holds the shared matcher to GitHub's
// pathname glob syntax and distinguishes an unsupported pattern from a non-match.
func TestRulesetRefNameMatchesGitHubPatterns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pattern, branch         string
		isDefault, match, wrong bool
	}{
		{"~ALL", "topic/nested", false, true, false},
		{"~DEFAULT_BRANCH", "trunk", true, true, false},
		{"~DEFAULT_BRANCH", "main", false, false, false},
		{"refs/heads/qa/*", "qa/a", false, true, false},
		{"refs/heads/qa/*", "qa/a/b", false, false, false},
		{"refs/heads/qa/**", "qa/a/b", false, false, false},
		{"refs/heads/qa/**/*", "qa/a", false, true, false},
		{"refs/heads/qa/**/*", "qa/a/b/c", false, true, false},
		{"refs/heads/qa**/**/*", "quality/a/b", false, false, false},
		{"refs/heads/qa**/**/*", "qa-team/a/b", false, true, false},
		{"refs/heads/**/fix/**/x", "nested/fix/a/b/x", false, true, false},
		{"refs/heads/qa/?", "qa/a/b", false, false, false},
		{"refs/heads/*??", "€", false, false, false},
		{"refs/heads/*??", "€a", false, true, false},
		{"refs/heads/**/*[!a][!b]", "qa/€", false, false, false},
		{"refs/heads/**/*[!a][!b]", "qa/€c", false, true, false},
		{"refs/heads/[ab]?", "az", false, true, false},
		{"refs/heads/[a/]x", "ax", false, true, false},
		{"refs/heads/[a/]x", "a/x", false, false, false},
		{"refs/heads/[!a]?", "bz", false, true, false},
		{"refs/heads/[!a]?", "az", false, false, false},
		{"refs/heads/[z-m]ain", "main", false, true, false},
		{"refs/heads/[m[^]ain", "main", true, true, false},
		{"refs/heads/[]m]ain", "main", true, true, false},
		{"refs/heads/[]m]ain", "]ain", false, true, false},
		{"refs/heads/[]m]ain", "xain", false, false, false},
		{"refs/heads/[!]]*", "!]topic", false, true, false},
		{"refs/heads/[!]]*", "]topic", false, false, false},
		{"refs/heads/[]m/]ain", "main", true, true, false},
		{"refs/heads/[]-a]ain", "_ain", false, false, false},
		{"refs/heads/[]ain", "main", true, false, true},
		{"refs/heads/[!]ain", "main", true, false, true},
		{"refs/heads/{a,b}", "a", false, false, false},
		{"refs/heads/{a,b}", "{a,b}", false, true, false},
		{"refs/heads/[^a]", "b", false, false, true},
		{`refs/heads/\*`, "main", true, false, true},
		{"refs/heads/[", "main", true, false, true},
		{"~UNRECOGNIZED", "main", true, false, true},
	} {
		c := RulesetRefNameCondition{Include: []string{tc.pattern}}
		got, err := c.MatchesBranch(tc.branch, tc.isDefault)
		if got != tc.match || (err != nil) != tc.wrong {
			t.Errorf("%q against %q: matched = %t, error = %v; want %t, error = %t", tc.pattern, tc.branch, got, err, tc.match, tc.wrong)
		}
	}
}

// TestRulesetRefNameExclusionsCannotHideAnUnreadPattern checks that exclusions
// override a match, but an unread pattern in either list does not yield a result.
func TestRulesetRefNameExclusionsCannotHideAnUnreadPattern(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		include, exclude []string
		wrong            bool
	}{
		{[]string{"~ALL"}, []string{"refs/heads/release/*"}, false},
		{[]string{"~ALL", "~UNKNOWN"}, []string{"refs/heads/release/*"}, true},
		{[]string{"refs/heads/main"}, []string{"refs/heads/["}, true},
	} {
		c := RulesetRefNameCondition{Include: tc.include, Exclude: tc.exclude}
		got, err := c.MatchesBranch("release/v2", false)
		if got || (err != nil) != tc.wrong {
			t.Errorf("%+v: got %t, error = %v; want no match, error = %t", c, got, err, tc.wrong)
		}
	}
}

// GitHub's exact read answers 404 for a name that is no branch's (a SHA, `main~1`, `HEAD`,
// `refs/heads/main`, a prefix of a branch's name), 409 for an empty repository, and 422 for a
// name it refuses; each is ErrNoBranch naming the branch and the repository, and no SHA.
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

// A read the architecture import makes, refused with a status GitHub gives, carries that status as a
// *StatusError, so the import can tell a 5xx it tries again from a refusal it records at once. The
// text stays the one StatusText words.
func TestTheImportsReadsCarryTheStatusGitHubRefusedThemWith(t *testing.T) {
	t.Parallel()
	client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"message":"Bad Gateway"}`)
	})
	ctx, token := context.Background(), "ghs_installation"
	reads := map[string]func() error{
		"CheckSource": func() error { _, err := client.CheckSource(ctx, "legion", "arch"); return err },
		"Branch":      func() error { _, err := client.Branch(ctx, token, "legion", "arch", "main"); return err },
		"Ref":         func() error { _, err := client.Ref(ctx, token, "legion", "arch", "main"); return err },
		"Dir":         func() error { _, err := client.Dir(ctx, token, "legion", "arch", mainCommit, "docs", nil); return err },
		"blob": func() error {
			_, err := client.blob(ctx, token, client.base+"/repos/legion/arch", "docs/a.md", mainCommit)
			return err
		},
	}
	for name, read := range reads {
		err := read()
		status, ok := errors.AsType[*StatusError](err)
		if !ok || status.Status != http.StatusBadGateway || !strings.Contains(err.Error(), "status 502: ") {
			t.Errorf("%s on a 502: err=%v; want a *StatusError of 502 worded as StatusText", name, err)
		}
	}
}

// A token mint GitHub fails with a 5xx carries that status as a *StatusError, so a caller that
// tries a 5xx again (the architecture import's push retry) tries the mint again. The error's text
// stays the one StatusText words.
func TestATokenMintGitHubFailedWithA5xxCarriesItsStatus(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /app/installations/7":
					fmt.Fprint(w, `{"id":7,"app_slug":"dispatch-test","permissions":{"contents":"read"}}`)
				case "POST /app/installations/7/access_tokens":
					w.WriteHeader(status)
					fmt.Fprint(w, `{"message":"refused"}`)
				default:
					githubtest.Unexpected(t, w, r)
				}
			})
			_, err := client.Token(context.Background(), 7)
			got, typed := errors.AsType[*StatusError](err)
			if !typed || got.Status != status || !strings.Contains(err.Error(), fmt.Sprintf("status %d: ", status)) {
				t.Fatalf("a mint GitHub answered %d: err=%v; want a *StatusError of %d worded as StatusText", status, err, status)
			}
		})
	}
}
