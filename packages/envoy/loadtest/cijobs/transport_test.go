package cijobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "captured", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func capturedAnswer(t testing.TB, name string) Answer {
	t.Helper()
	a, err := ParseHTTP(fixture(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return a
}
func compact(t testing.TB, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
func TestTheTransportParsesCapturedAnswers(t *testing.T) {
	t.Parallel()
	t.Run("HTTP broker route", testHTTPRoute)
	names := []string{"runs-hour.json", "runs-saturated.json", "runs-past-limit.json", "jobs-all-p1.json", "jobs-all-p2.json", "attempt-jobs.json", "approvals-empty.json", "environments-branch-policy.json", "environments-reviewers.json", "deployments.json", "deployment-statuses.json", "approvals.json", "check-runs.json", "installation-repositories.json", "run-jobs-not-found.json", "run.json", "run-not-found.json", "check-runs-no-commit.json", "run-attempt-1.json", "run-attempt-2.json", "secondary-retry-after.http", "secondary-403.http", "secondary-429.http", "primary-exhausted.http", "integration-refused.http", "saml-refused.http", "server-error.http", "runs-empty.json", "commits-window.json", "pulls-updated.json", "deployment-statuses-job-url.json", "check-runs-p1.json", "check-runs-p2.json", "approvals-repository-200.json", "deployments-refused.json"}
	names = append(names, "branches.json", "branch-commits.json", "check-suites.json", "suite-check-runs.json", "superseded-check-runs.json", "broker-grant-ended.http", "broker-grant-read-failed.http")
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			a := capturedAnswer(t, name)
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
			case "broker-grant-ended.http":
				want = 407
			case "broker-grant-read-failed.http":
				want = 503
			case "server-error.http":
				want = 502
			}
			if a.Status != want || !json.Valid(a.Body) || a.Header.Get("Content-Type") == "" {
				t.Fatalf("answer %+v", a)
			}
			a.Seq = 1
			a.Installation = "0000000001"
			a.Purpose = "runs"
			var b bytes.Buffer
			if err := EncodeAnswer(&b, a); err != nil {
				t.Fatal(err)
			}
			again, err := DecodeAnswer(&b)
			if err != nil || again.Status != want || !bytes.Equal(compact(t, a.Body), compact(t, again.Body)) {
				t.Fatalf("round trip %+v %v", again, err)
			}
		})
	}
	t.Run("pagination links and rate headers", func(t *testing.T) {
		a := capturedAnswer(t, "runs-hour.json")
		n, ok := a.RateLimit()
		if !ok || n != 15000 || a.Next() == "" || a.Last() == "" {
			t.Fatalf("headers %v", a.Header)
		}
		if _, ok := a.Reset(); !ok {
			t.Fatal("reset lost")
		}
		if _, ok := a.Remaining(); !ok {
			t.Fatal("remaining lost")
		}
		if d, ok := capturedAnswer(t, "secondary-retry-after.http").RetryAfter(time.Now()); !ok || d != time.Minute {
			t.Fatal("retry lost")
		}
	})
	t.Run("text body and interim response", func(t *testing.T) {
		a, err := ParseHTTP([]byte("HTTP/1.1 200 Connection established\r\n\r\nHTTP/2 502 Bad Gateway\r\ncontent-type: text/plain\r\nx-repeat: one\r\nx-repeat: two\r\n\r\nupstream failed\n"))
		if err != nil || a.Status != 502 || a.BodyText != "upstream failed\n" || len(a.Header.Values("X-Repeat")) != 2 {
			t.Fatalf("%+v %v", a, err)
		}
	})
	t.Run("two page response stream", func(t *testing.T) {
		var pages []string
		if err := json.Unmarshal(fixture(t, "check-runs-two-pages.json"), &pages); err != nil {
			t.Fatal(err)
		}
		rows := 0
		for _, page := range pages {
			a, err := ParseHTTP([]byte(page))
			if err != nil {
				t.Fatal(err)
			}
			var b struct {
				Checks []json.RawMessage `json:"check_runs"`
			}
			if err = json.Unmarshal(a.Body, &b); err != nil {
				t.Fatal(err)
			}
			rows += len(b.Checks)
		}
		if rows != 101 {
			t.Fatalf("rows %d", rows)
		}
	})
	for _, name := range []string{"transport-eof.json", "transport-timeout.json"} {
		t.Run(name, func(t *testing.T) {
			var b struct {
				Stdout, Stderr string
				Exit           int
			}
			if err := json.Unmarshal(fixture(t, name), &b); err != nil {
				t.Fatal(err)
			}
			tr := BrokerTransport{Profile: "OTHER_OWNER_READ", Dir: t.TempDir(), Reason: "Read retained records", Run: func(context.Context, Command) Output {
				return Output{Stdout: []byte(b.Stdout), Stderr: []byte("agent-secrets: OTHER_OWNER_READ from fixture\n" + b.Stderr), ExitCode: b.Exit, Err: io.EOF}
			}}
			a, err := tr.Get(t.Context(), "repos/owner-a/repo-0001")
			if err == nil || a.ErrorKind != FailureTransport {
				t.Fatalf("%+v %v", a, err)
			}
		})
	}
}
func TestARepositoryOfAnOwnerTheRolesAppDoesNotReachIsReadThroughTheBroker(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		own, denied bool
	}{{"primary broker reaches owner", true, false}, {"alternate broker reads owner", false, false}, {"neither route available", false, true}} {
		t.Run(row.name, func(t *testing.T) {
			primary, alternate := 0, 0
			router := Router{Owners: []string{"owner-a"}, Primary: transportFunc(func(context.Context, string) (Answer, error) {
				primary++
				return answerJSON(map[string]bool{"ok": true}), nil
			}), Broker: BrokerTransport{Dir: t.TempDir(), Reason: "Read retained records", Profile: "OTHER_OWNER_READ", Run: func(_ context.Context, c Command) Output {
				alternate++
				if c.Args[0] != "OTHER_OWNER_READ" || !strings.Contains(strings.Join(c.Args, " "), "--target owner-b/repo-0001") {
					t.Fatalf("broker argv %q", c.Args)
				}
				if row.denied {
					return Output{Err: errors.New("refused"), ExitCode: 77, Stderr: []byte("agent-secrets: denied")}
				}
				return Output{Stdout: []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{}")}
			}}}
			owner := "owner-b"
			if row.own {
				owner = "owner-a"
			}
			a, err := router.Get(t.Context(), "repos/"+owner+"/repo-0001")
			if row.denied {
				if err == nil || a.ErrorKind != FailureRefused {
					t.Fatalf("%+v %v", a, err)
				}
			} else if err != nil || a.Status != 200 {
				t.Fatalf("%+v %v", a, err)
			}
			if row.own && (primary != 1 || alternate != 0) || !row.own && (primary != 0 || alternate != 1) {
				t.Fatalf("primary=%d alternate=%d", primary, alternate)
			}
		})
	}
}
func TestTheBrokerProfileIsRequiredAndValidated(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{"", "lowercase", "_READ", "1READ", "OTHER-READ", "OTHER READ", "READ; exit 1", "OTHER_OWNER_READ\n", "READ\x00"} {
		t.Run(profile, func(t *testing.T) {
			calls := 0
			tr := BrokerTransport{Profile: profile, Dir: t.TempDir(), Reason: "Read retained records", Run: func(context.Context, Command) Output { calls++; return Output{} }}
			a, err := tr.Get(t.Context(), "repos/owner-a/repo-0001")
			if err == nil || a.ErrorKind != FailureRefused || calls != 0 {
				t.Fatalf("%+v %v calls=%d", a, err, calls)
			}
		})
	}
}
func TestTheBrokerUsesTheSelectedProfile(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{"OTHER_OWNER_READ", "R", "READ_2"} {
		t.Run(profile, func(t *testing.T) {
			tr := BrokerTransport{Profile: profile, Dir: t.TempDir(), Reason: "Read retained records", Run: func(_ context.Context, c Command) Output {
				script := strings.Join(c.Args, " ")
				if c.Args[0] != profile || !strings.Contains(script, `k="$`+profile+`" && unset `+profile) || !strings.Contains(script, "-H @-") {
					t.Fatalf("credential passed unsafely in argv %q", c.Args)
				}
				return Output{Stdout: []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{}")}
			}}
			a, err := tr.Get(t.Context(), "repos/owner-a/repo-0001/actions/runs?per_page=100&branch=$(never-run)")
			if err != nil || a.Status != 200 {
				t.Fatalf("%+v %v", a, err)
			}
		})
	}
}
