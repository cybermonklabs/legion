package cijobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, e := os.ReadFile(filepath.Join("testdata", "captured", name))
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func capturedAnswer(t testing.TB, name string) Answer {
	t.Helper()
	a, e := ParseHTTP(fixture(t, name))
	if e != nil {
		t.Fatal(e)
	}
	return a
}

func TestTheTransportParsesCapturedAnswers(t *testing.T) {
	t.Parallel()
	t.Run("HTTP broker route", testHTTPRoute)
	namesV24 := []string{"runs-empty.json", "commits-window.json", "pulls-updated.json", "deployment-statuses-job-url.json", "check-runs-p1.json", "check-runs-p2.json", "approvals-repository-200.json", "deployments-refused.json"}
	names := []string{"runs-hour.json", "runs-saturated.json", "runs-past-limit.json", "jobs-all-p1.json", "jobs-all-p2.json", "attempt-jobs.json", "approvals-empty.json", "environments-branch-policy.json", "environments-reviewers.json", "deployments.json", "deployment-statuses.json", "approvals.json", "check-runs.json", "installation-repositories.json", "run-jobs-not-found.json", "run.json", "run-not-found.json", "check-runs-no-commit.json", "run-attempt-1.json", "run-attempt-2.json", "secondary-retry-after.http", "secondary-403.http", "secondary-429.http", "primary-exhausted.http", "integration-refused.http", "saml-refused.http", "server-error.http"}
	names = append(names, namesV24...)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			raw := fixture(t, name)
			want := 200
			switch name {
			case "run-jobs-not-found.json", "run-not-found.json":
				want = 404
			case "check-runs-no-commit.json":
				want = 422
			case "secondary-retry-after.http", "secondary-403.http", "primary-exhausted.http", "integration-refused.http", "saml-refused.http", "deployments-refused.json":
				want = 403
			case "secondary-429.http":
				want = 429
			case "server-error.http":
				want = 502
			}
			tr := GHTransport{Dir: t.TempDir(), Run: func(ctx context.Context, c Command) Output {
				if !reflect.DeepEqual(c.Args, []string{"api", "-i", "repos/owner-a/repo-0001"}) {
					t.Fatalf("argv %q", c.Args)
				}
				var err error
				if want >= 400 {
					err = errors.New("exit status 1")
				}
				return Output{Stdout: raw, Stderr: []byte("gh: refused\n"), Err: err, ExitCode: 1}
			}}
			a, e := tr.Get(t.Context(), "repos/owner-a/repo-0001")
			if e != nil || a.Status != want || !json.Valid(a.Body) {
				t.Fatalf("status %d error %v body %s", a.Status, e, a.Body)
			}
			if a.Header.Get("Content-Type") == "" {
				t.Fatal("lost canonical headers")
			}
			if a.Call != "repos/owner-a/repo-0001" {
				t.Fatal("lost exact call")
			}
			a.Seq = 1
			a.Installation = "0000000001"
			a.Purpose = "runs"
			a.At = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
			var buf bytes.Buffer
			if e := EncodeAnswer(&buf, a); e != nil {
				t.Fatal(e)
			}
			again, e := DecodeAnswer(&buf)
			if e != nil || again.Status != want || !bytes.Equal(compact(t, a.Body), compact(t, again.Body)) {
				t.Fatalf("envelope round trip: %+v %v", again, e)
			}
		})
	}
	for _, row := range []struct {
		name string
		kind FailureKind
	}{{"transport-eof.json", FailureTransport}, {"transport-timeout.json", FailureTransport}, {"session-budget.json", FailureBudget}, {"repository-refused.json", FailureRefused}} {
		t.Run(row.name, func(t *testing.T) {
			var saved struct {
				Stdout, Stderr string
				Exit           int
			}
			if e := json.Unmarshal(fixture(t, row.name), &saved); e != nil {
				t.Fatal(e)
			}
			at := time.Date(2026, 12, 8, 0, 45, 0, 0, time.UTC)
			tr := GHTransport{Dir: t.TempDir(), Now: func() time.Time { return at }, Run: func(context.Context, Command) Output {
				return Output{Stdout: []byte(saved.Stdout), Stderr: []byte(saved.Stderr), ExitCode: saved.Exit, Err: errors.New("subprocess failed")}
			}}
			a, e := tr.Get(t.Context(), "repos/owner-a/repo-0001")
			var re *ReadError
			if !errors.As(e, &re) || re.Kind != row.kind || a.Error == "" || a.Status != 0 {
				t.Fatalf("answer %+v error %v", a, e)
			}
			if row.kind == FailureBudget && !a.RetryAt.Equal(at.Truncate(time.Hour).Add(time.Hour)) {
				t.Fatalf("renewal %s", a.RetryAt)
			}
		})
	}
	t.Run("header helpers", func(t *testing.T) {
		a := capturedAnswer(t, "runs-hour.json")
		limit, ok := a.RateLimit()
		if !ok || limit != 15000 {
			t.Fatalf("limit %d %t", limit, ok)
		}
		if _, ok := a.Remaining(); !ok {
			t.Fatal("remaining")
		}
		if _, ok := a.Reset(); !ok {
			t.Fatal("reset")
		}
		if a.Next() == "" || a.Last() == "" {
			t.Fatalf("links %v", a.Header.Values("Link"))
		}
		r := capturedAnswer(t, "secondary-retry-after.http")
		if d, ok := r.RetryAfter(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)); !ok || d != 60*time.Second {
			t.Fatalf("retry %s %t", d, ok)
		}
	})
	t.Run("text body and interim response", func(t *testing.T) {
		a, e := ParseHTTP([]byte("HTTP/1.1 200 Connection established\r\n\r\nHTTP/2 502 Bad Gateway\r\ncontent-type: text/plain\r\nx-repeat: one\r\nx-repeat: two\r\n\r\nupstream failed\n"))
		if e != nil || a.Status != 502 || a.BodyText != "upstream failed\n" || len(a.Header.Values("X-Repeat")) != 2 {
			t.Fatalf("%+v %v", a, e)
		}
		var b bytes.Buffer
		if e := EncodeAnswer(&b, a); e != nil {
			t.Fatal(e)
		}
		v, e := DecodeAnswer(&b)
		if e != nil || v.BodyText != a.BodyText {
			t.Fatalf("%+v %v", v, e)
		}
	})
	t.Run("budget without renewal", func(t *testing.T) {
		at := time.Date(2026, 12, 8, 23, 59, 0, 0, time.UTC)
		tr := GHTransport{Dir: t.TempDir(), Now: func() time.Time { return at }, Run: func(context.Context, Command) Output {
			return Output{Stderr: []byte("legion gh: this session's budget of 1500 REST calls is spent"), Err: io.EOF}
		}}
		a, _ := tr.Get(t.Context(), "rate_limit")
		if !a.RetryAt.Equal(at.Truncate(time.Hour).Add(time.Hour)) {
			t.Fatal(a.RetryAt)
		}
	})
	t.Run("check-runs-two-pages.json", func(t *testing.T) {
		var pages []string
		if e := json.Unmarshal(fixture(t, "check-runs-two-pages.json"), &pages); e != nil {
			t.Fatal(e)
		}
		if len(pages) != 2 {
			t.Fatalf("pages %d", len(pages))
		}
		total, other := 0, 0
		for i, raw := range pages {
			tr := GHTransport{Dir: t.TempDir(), Run: func(context.Context, Command) Output { return Output{Stdout: []byte(raw)} }}
			a, e := tr.Get(t.Context(), "repos/owner-a/repo-0001/commits/0000000000000000000000000000000000000000/check-runs?per_page=100")
			if e != nil || a.Status != 200 {
				t.Fatalf("page %d: %+v %v", i+1, a, e)
			}
			var body struct {
				Total  int `json:"total_count"`
				Checks []struct {
					App struct {
						Slug string `json:"slug"`
					} `json:"app"`
				} `json:"check_runs"`
			}
			if e := json.Unmarshal(a.Body, &body); e != nil {
				t.Fatal(e)
			}
			want := 100
			if i == 1 {
				want = 1
			}
			if body.Total != 101 || len(body.Checks) != want {
				t.Fatalf("page %d: total %d rows %d", i+1, body.Total, len(body.Checks))
			}
			if i == 0 && (a.Next() == "" || a.Last() == "") || i == 1 && a.Next() != "" {
				t.Fatalf("page %d link %v", i+1, a.Header.Values("Link"))
			}
			total += len(body.Checks)
			for _, check := range body.Checks {
				if check.App.Slug != "github-actions" {
					other++
				}
			}
		}
		if total != 101 || other != 2 {
			t.Fatalf("total %d non-Actions %d", total, other)
		}
	})
}
func compact(t testing.TB, b []byte) []byte {
	t.Helper()
	var dst bytes.Buffer
	if e := json.Compact(&dst, b); e != nil {
		t.Fatal(e)
	}
	return dst.Bytes()
}

func TestARepositoryOfAnOwnerTheRolesAppDoesNotReachIsReadThroughTheBroker(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		own, refuse bool
	}{{"role App reaches owner", true, false}, {"broker reads other owner", false, false}, {"neither reads repository", false, true}} {
		t.Run(row.name, func(t *testing.T) {
			owners := t.TempDir()
			if e := os.Mkdir(filepath.Join(owners, "..data"), 0700); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(filepath.Join(owners, "renames.txt"), nil, 0600); e != nil {
				t.Fatal(e)
			}
			if row.own {
				if e := os.Mkdir(filepath.Join(owners, "..data", "owner-a"), 0700); e != nil {
					t.Fatal(e)
				}
				if e := os.Symlink(filepath.Join("..data", "owner-a"), filepath.Join(owners, "owner-a")); e != nil {
					t.Fatal(e)
				}
			}
			work := t.TempDir()
			ghCalls, brokerCalls := 0, 0
			run := func(_ context.Context, c Command) Output {
				if c.Dir != work {
					t.Fatalf("work dir %q", c.Dir)
				}
				if c.Binary == "fake-gh" {
					ghCalls++
					if !strings.Contains(strings.Join(c.Env, "\n"), "GH_CONFIG_DIR="+filepath.Join(owners, "owner-a")) {
						t.Fatal(c.Env)
					}
				} else {
					brokerCalls++
					if c.Binary != "fake-broker" || !strings.Contains(strings.Join(c.Args, " "), "--target owner-a/repo-0001") {
						t.Fatal(c)
					}
					script := strings.Join(c.Args, " ")
					if c.Args[0] != "OTHER_OWNER_READ" || !strings.Contains(script, `k="$OTHER_OWNER_READ" && unset OTHER_OWNER_READ`) || !strings.Contains(script, "-H @-") {
						t.Fatal("broker leaks credential", c.Args)
					}
					if row.refuse {
						return Output{Stderr: []byte("agent-secrets: denied"), ExitCode: 77, Err: errors.New("exit status 77")}
					}
				}
				return Output{Stdout: []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{}")}
			}
			router := Router{OwnersDir: owners, GH: GHTransport{Binary: "fake-gh", Dir: work, Env: []string{"GH_CONFIG_DIR=wrong"}, Run: run}, Broker: BrokerTransport{Binary: "fake-broker", Dir: work, Profile: "OTHER_OWNER_READ", Run: run, Reason: "Read the archived records"}}
			a, e := router.Get(t.Context(), "repos/owner-a/repo-0001/actions/runs?per_page=100")
			if row.refuse {
				var re *ReadError
				if !errors.As(e, &re) || re.Kind != FailureRefused || a.Error == "" {
					t.Fatalf("%+v %v", a, e)
				}
			} else if e != nil || a.Status != http.StatusOK {
				t.Fatalf("%+v %v", a, e)
			}
			if row.own && (ghCalls != 1 || brokerCalls != 0) || !row.own && (ghCalls != 0 || brokerCalls != 1) {
				t.Fatalf("gh %d broker %d", ghCalls, brokerCalls)
			}
		})
	}
}

func TestTheBrokerProfileIsRequiredAndValidated(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, profile string }{
		{"missing", ""},
		{"lowercase", "other_owner_read"},
		{"leading underscore", "_READ"},
		{"leading digit", "1READ"},
		{"hyphen", "OTHER-READ"},
		{"space", "OTHER READ"},
		{"shell metacharacters", "READ; exit 1"},
		{"newline", "OTHER_OWNER_READ\n"},
		{"NUL", "READ\x00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls := 0
			transport := BrokerTransport{
				Profile: row.profile, Dir: t.TempDir(), Reason: "Read archived records",
				Run: func(context.Context, Command) Output {
					calls++
					return Output{Stdout: []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{}")}
				},
			}
			answer, err := transport.Get(t.Context(), "repos/owner-a/repo-0001/actions/runs?per_page=100")
			var refused *ReadError
			if !errors.As(err, &refused) || refused.Kind != FailureRefused || answer.Error == "" || calls != 0 {
				t.Fatalf("profile was not refused before execution: answer %+v error %v calls %d", answer, err, calls)
			}
		})
	}
}

func TestTheBrokerUsesTheSelectedProfile(t *testing.T) {
	t.Parallel()
	const call = "repos/owner-a/repo-0001/actions/runs?per_page=100&branch=$(never-run)"
	for _, profile := range []string{"OTHER_OWNER_READ", "R", "READ_2"} {
		t.Run(profile, func(t *testing.T) {
			transport := BrokerTransport{
				Profile: profile, Dir: t.TempDir(), Reason: "Read archived records",
				Run: func(_ context.Context, command Command) Output {
					if len(command.Args) != 11 || command.Args[0] != profile || command.Args[10] != call {
						t.Fatalf("profile or positional path changed: %q", command.Args)
					}
					script := command.Args[8]
					if !strings.HasPrefix(script, `k="$`+profile+`" && unset `+profile+` && `) ||
						!strings.Contains(script, `printf "Authorization: Bearer %s" "$k" | curl`) ||
						!strings.Contains(script, `-H @-`) ||
						!strings.HasSuffix(script, `"https://api.github.com/$1"`) ||
						strings.Contains(script, call) {
						t.Fatalf("unsafe broker script: %q", script)
					}
					return Output{Stdout: []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{}")}
				},
			}
			if answer, err := transport.Get(t.Context(), call); err != nil || answer.Status != 200 {
				t.Fatalf("answer %+v error %v", answer, err)
			}
		})
	}
	for _, row := range []struct {
		name, stderr string
		kind         FailureKind
	}{
		{"granted then transport failure", "agent-secrets: OTHER_OWNER_READ from fixture\ncurl: empty reply", FailureTransport},
		{"refused before grant", "agent-secrets: denied", FailureRefused},
		{"a different grant is not this profile", "agent-secrets: ANOTHER_READ from fixture\ncurl: empty reply", FailureRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			transport := BrokerTransport{
				Profile: "OTHER_OWNER_READ", Dir: t.TempDir(), Reason: "Read archived records",
				Run: func(context.Context, Command) Output {
					return Output{Stderr: []byte(row.stderr), Err: errors.New("subprocess failed"), ExitCode: 1}
				},
			}
			answer, err := transport.Get(t.Context(), call)
			var read *ReadError
			if !errors.As(err, &read) || read.Kind != row.kind || answer.ErrorKind != row.kind {
				t.Fatalf("answer %+v error %v", answer, err)
			}
		})
	}
}
