package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func landClient(t *testing.T, handle http.HandlerFunc) *githubapp.Client {
	t.Helper()
	return landClientForApp(t, "merge-bot-tests", handle)
}

func landClientForApp(t *testing.T, slug string, handle http.HandlerFunc, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			_, _ = fmt.Fprintf(w, `{"id":42,"slug":%q}`, slug)
		case "/repos/acme/widgets/installation":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"actions":"write","checks":"write","contents":"write","metadata":"read"}}`)
		case "/repos/acme/widgets":
			_, _ = fmt.Fprint(w, `{"id":11,"full_name":"acme/widgets"}`)
		case "/app/installations/7/access_tokens":
			var body struct {
				RepositoryIDs []int64           `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if len(body.RepositoryIDs) > 0 {
				t.Errorf("a repository-scoped token was minted: %+v", body)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "read-token", "expires_at": time.Now().Add(time.Hour), "permissions": body.Permissions, "repositories": []map[string]any{{"id": 11, "full_name": "acme/widgets"}}})
		default:
			handle(w, r)
		}
	}})
	_, pem := githubtest.Key(t)
	c, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.land", PEM: pem}, base, options...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEventRunsListsTheEventsRunsAtTheExactCommit(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/workflows/ci.yaml/runs" || r.URL.Query().Get("event") != mergebot.StagingRunEvent || r.URL.Query().Get("head_sha") != head {
			t.Errorf("read %s", r.URL)
		}
		_, _ = fmt.Fprintf(w, `{"total_count":4,"workflow_runs":[`+
			`{"id":701,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1,"actor":{"login":"merge-bot-tests[bot]"}},`+
			`{"id":702,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"workflow_dispatch","status":"completed","run_attempt":1,"actor":{"login":"merge-bot-tests[bot]"}},`+
			`{"id":703,"head_sha":%[2]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","run_attempt":1,"actor":{"login":"merge-bot-tests[bot]"}},`+
			`{"id":704,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1,"actor":{"login":"octocat"}}]}`, head, other)
	})
	runs, err := mergebotgithub.New(client).EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent, "automation/merge-bot/x/1")
	if err != nil || len(runs) != 1 || runs[0].ID != 701 || !runs[0].Completed || runs[0].Branch != "automation/merge-bot/x/1" || runs[0].Conclusion != "success" {
		t.Fatalf("runs=%+v err=%v; want run 701 alone, the App's push run", runs, err)
	}
}

func TestEventRunsKeepsTheWriterAppsRunsWhereItIsNotTheReadsApp(t *testing.T) {
	main := landClientForApp(t, "legion-envoy", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/workflows/ci.yaml/runs" {
			t.Errorf("read %s", r.URL)
		}
		_, _ = fmt.Fprintf(w, `{"total_count":3,"workflow_runs":[`+
			`{"id":701,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1,"actor":{"login":"legion-envoy[bot]"}},`+
			`{"id":702,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1,"actor":{"login":"legion-implementer[bot]"}},`+
			`{"id":703,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1,"actor":{"login":"octocat"}}]}`, head)
	})
	runs, err := mergebotgithub.New(main).WithWriterApp(5341240, "legion-implementer").EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent, "automation/merge-bot/x/1")
	if err != nil || len(runs) != 1 || runs[0].ID != 702 {
		t.Fatalf("runs=%+v err=%v; want run 702 alone, the writer App's", runs, err)
	}
}

func TestEventRunsKeepsTheOriginalAttemptAfterARerun(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/workflows/ci.yaml/runs":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":701,"head_sha":%q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"in_progress","run_attempt":2,"actor":{"login":"merge-bot-tests[bot]"}}]}`, head)
		case "/repos/acme/widgets/actions/runs/701/attempts/1":
			_, _ = fmt.Fprintf(w, `{"id":701,"head_sha":%q,"status":"completed","conclusion":"failure","run_attempt":1}`, head)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
		}
	})
	runs, err := mergebotgithub.New(client).EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent, "automation/merge-bot/x/1")
	if err != nil || len(runs) != 1 || runs[0].ID != 701 || !runs[0].Completed || runs[0].Attempt != 1 || runs[0].Conclusion != "failure" {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
}

func TestEventRunsReadsNoAttemptOfARunOnAnotherRef(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/workflows/ci.yaml/runs" {
			t.Errorf("read %s, want the runs listing alone", r.URL)
			w.WriteHeader(404)
			return
		}
		_, _ = fmt.Fprintf(w, `{"total_count":2,"workflow_runs":[`+
			`{"id":701,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"in_progress","run_attempt":1,"actor":{"login":"merge-bot-tests[bot]"}},`+
			`{"id":401,"head_sha":%[1]q,"head_branch":"automation/merge-bot/y/1","event":"push","status":"completed","conclusion":"success","run_attempt":2,"actor":{"login":"merge-bot-tests[bot]"}}]}`, head)
	})
	runs, err := mergebotgithub.New(client).EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent, "automation/merge-bot/x/1")
	if err != nil || len(runs) != 1 || runs[0].ID != 701 {
		t.Fatalf("runs=%+v err=%v; want run 701 alone, the run on the staging's ref, and no attempt read of run 401", runs, err)
	}
}

func TestLandReadsTheCommitsTreeParentsCommitterDateAndMessage(t *testing.T) {
	message := "A change (#7)\n\nTrain-Run: 41\nTrain-Member: #7 " + head
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/git/commits/"+head {
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
			return
		}
		_, _ = fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q},"parents":[{"sha":%q}],"committer":{"name":"GitHub","email":"noreply@github.com","date":"2026-12-07T10:00:05+01:00"},"message":%q}`, head, other, other, message)
	})
	commit, err := mergebotgithub.New(client).Commit(t.Context(), repo, head)
	if err != nil || commit.Tree != other || !reflect.DeepEqual(commit.Parents, []string{other}) || !commit.CommittedAt.Equal(time.Date(2026, 12, 7, 9, 0, 5, 0, time.UTC)) || commit.Message != message {
		t.Fatalf("commit=%+v err=%v", commit, err)
	}
}

func TestMainFailureOwnerReadsThePackageAtTheLandedCommit(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.URL.Path != "/repos/acme/widgets/commits" || query.Get("sha") != head ||
			query.Get("path") != "some/package" || query.Get("per_page") != "1" {
			t.Errorf("commit history request = %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprintf(w, `[{"sha":%q}]`, other)
	})
	reads, ok := any(mergebotgithub.New(client)).(interface {
		LastPackageCommit(context.Context, string, string, string) (string, error)
	})
	if !ok {
		t.Fatal("the merge bot cannot identify the last change to a failed target's package")
	}
	got, err := reads.LastPackageCommit(t.Context(), repo, head, "some/package")
	if err != nil || got != other {
		t.Fatalf("last package commit = %q, %v; want %q", got, err, other)
	}
}

func TestLandWritesSquashMergesPinnedToTheTestedHead(t *testing.T) {
	var bodies []map[string]any
	status := http.StatusOK
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+placeholder(brokertokens.GITHUB_MERGE_BOT_LAND) {
			t.Errorf("%s %s under %q", r.Method, r.URL, got)
		}
		var body map[string]any
		if r.Method == http.MethodPut {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			bodies = append(bodies, body)
		}
		switch {
		case status != http.StatusOK:
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, `{"message":"Required status check \"merge-bot\" was not set by the expected GitHub app."}`)
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widgets/pulls/7/merge":
			_, _ = fmt.Fprintf(w, `{"sha":%q,"merged":true}`, other)
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widgets/pulls/8/merge-async":
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprint(w, `{"status":"pending","uuid":"request-1"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/8/merge-async/request-1":
			_, _ = fmt.Fprintf(w, `{"status":"merged","details":{"message":"Pull request was merged.","sha":%q}}`, other)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	})
	writes := mergebotgithub.NewLandWrites(client, nil, &brokerGrants{})
	message := "Train-Run: 41\nTrain-Member: #7 " + head
	if commit, err := writes.SquashMerge(t.Context(), repo, 7, head, message, false); err != nil || commit != other {
		t.Fatalf("squash merge = %q, %v", commit, err)
	}
	stackMessage := "Train-Run: build:01940000-0000-7000-8000-000000000001/1\nTrain-Member: #7 " + head + "\nTrain-Member: #8 " + other
	request, err := writes.MergeStack(t.Context(), repo, 8, head, stackMessage, false)
	if err != nil || request != "request-1" {
		t.Fatalf("stack merge = %q, %v", request, err)
	}
	if state, err := writes.StackMerge(t.Context(), repo, 8, request); err != nil || state.Status != mergebot.StackMergeMerged || state.Commit != other {
		t.Fatalf("stack merge result = %+v, %v", state, err)
	}
	if len(bodies) != 2 {
		t.Fatalf("merge request bodies %v, want the squash merge's and the stack merge's", bodies)
	}
	for i, body := range bodies {
		wantMessage := []string{message, stackMessage}[i]
		if body["commit_message"] != wantMessage {
			t.Fatalf("merge body %v, want commit_message %q", body, wantMessage)
		}
		if _, action := body["merge_action"]; action || body["merge_method"] != "squash" || body["sha"] != head || len(body) != 3 {
			t.Fatalf("merge request body %v, want squash pinned to %s, three keys and no merge_action", body, head)
		}
	}
	status = http.StatusMethodNotAllowed
	var refusal *mergebot.MergeRefusal
	var notSent *mergebot.MergeNotSent
	if _, err := writes.SquashMerge(t.Context(), repo, 7, head, "", false); !errors.As(err, &refusal) {
		t.Fatalf("a 405 = %v, want a refusal", err)
	}
	if _, sent := bodies[len(bodies)-1]["commit_message"]; sent {
		t.Fatalf("a squash merge with no message sent %v, want no commit_message", bodies[len(bodies)-1])
	}
	status = http.StatusBadGateway
	if _, err := writes.SquashMerge(t.Context(), repo, 7, head, "", false); err == nil || errors.As(err, &refusal) || errors.As(err, &notSent) {
		t.Fatalf("a 502 = %v, want an error of unknown outcome", err)
	}
}

// TestLandWritesClassifyAnEndedGrantsProxyRefusalAsNotSent: an answer the secrets broker's proxy
// wrote itself (Cipher-Proxy-Forwarded false or unknown) is never GitHub's refusal, at any status.
// With false the call never left the proxy, so it was not sent; with unknown it may have reached
// GitHub, so its outcome is unknown. Either way the proxy's words are in no refusal. Control: a 405
// that GitHub gave (no header) is a refusal that holds GitHub's message, and its 403 (true) is a
// call GitHub did not act on.
func TestLandWritesClassifyAnEndedGrantsProxyRefusalAsNotSent(t *testing.T) {
	const proxyWords = "airlock: the broker released no value for PROBE_NAME (answer 1)"
	status := http.StatusProxyAuthRequired
	forwarded := "false"
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if forwarded != "" {
			w.Header().Set("Cipher-Proxy-Forwarded", forwarded)
		}
		w.WriteHeader(status)
		if forwarded == "false" || forwarded == "unknown" {
			_, _ = fmt.Fprint(w, proxyWords)
			return
		}
		_, _ = fmt.Fprint(w, `{"message":"Required status check \"merge-bot\" is expected."}`)
	})
	writes := mergebotgithub.NewLandWrites(client, nil, &brokerGrants{})
	merges := map[string]func() error{
		"squash merge": func() error { _, err := writes.SquashMerge(t.Context(), repo, 7, head, "", false); return err },
		"stack merge":  func() error { _, err := writes.MergeStack(t.Context(), repo, 8, head, "", false); return err },
	}
	const (
		refused = "a refusal"
		unsent  = "a request never sent"
		unknown = "an unknown outcome"
		unacted = "a call GitHub did not act on"
	)
	rows := []struct {
		status          int
		forwarded, want string
	}{
		{http.StatusProxyAuthRequired, "false", unsent},
		{http.StatusForbidden, "false", unsent},
		{http.StatusConflict, "false", unsent},
		{http.StatusForbidden, "unknown", unknown},
		{http.StatusProxyAuthRequired, "unknown", unknown},
		{http.StatusProxyAuthRequired, "true", unknown},
		{http.StatusProxyAuthRequired, "", unknown},
		{http.StatusMethodNotAllowed, "", refused},
		{http.StatusForbidden, "true", unacted},
	}
	for name, merge := range merges {
		for _, row := range rows {
			status, forwarded = row.status, row.forwarded
			err := merge()
			var refusal *mergebot.MergeRefusal
			var notSent *mergebot.MergeNotSent
			var notApplied *mergebot.MergeNotApplied
			got := unknown
			switch {
			case err == nil:
				got = "no error"
			case errors.As(err, &refusal):
				got = refused
			case errors.As(err, &notSent):
				got = unsent
			case errors.As(err, &notApplied):
				got = unacted
			}
			if got != row.want {
				t.Errorf("%s answered %d with Cipher-Proxy-Forwarded %q = %v (%s); want %s", name, row.status, row.forwarded, err, got, row.want)
			}
			if refusal != nil && strings.Contains(refusal.Reason, "airlock") {
				t.Errorf("%s answered %d with Cipher-Proxy-Forwarded %q: the refusal %q holds the proxy's words", name, row.status, row.forwarded, refusal.Reason)
			}
		}
	}
}

func TestLandWritesTakeBadCredentialsAsAFaultNotARefusal(t *testing.T) {
	status, message := http.StatusUnauthorized, "Bad credentials"
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"message":%q}`, message)
	})
	writes := mergebotgithub.NewLandWrites(client, nil, &brokerGrants{})
	for name, merge := range map[string]func() error{
		"squash merge": func() error { _, err := writes.SquashMerge(t.Context(), repo, 7, head, "", false); return err },
		"stack merge":  func() error { _, err := writes.MergeStack(t.Context(), repo, 8, head, "", false); return err },
	} {
		for _, answer := range []struct {
			status  int
			message string
		}{
			{http.StatusUnauthorized, "Bad credentials"},
			{http.StatusTooManyRequests, "Too many requests"},
			{http.StatusForbidden, "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."},
			{http.StatusForbidden, "Resource not accessible by integration"},
		} {
			var refusal *mergebot.MergeRefusal
			var notSent *mergebot.MergeNotSent
			var notApplied *mergebot.MergeNotApplied
			status, message = answer.status, answer.message
			if err := merge(); !errors.As(err, &notApplied) || errors.As(err, &refusal) || errors.As(err, &notSent) {
				t.Fatalf("%s answered %d %q = %v; want a call GitHub did not act on, which the bot calls again after its wait", name, status, message, err)
			}
		}
	}
}

// GitHub answers a stack call 409 while another asynchronous merge request of that pull request is
// pending, so the call is not acted on and is made again after the wait. A squash's 409 stays a
// refusal: GitHub answers it when the head moved.
func TestLandWritesTakeAStackCallsConflictAsNotActedOn(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		if strings.HasSuffix(r.URL.Path, "/merge-async") {
			_, _ = fmt.Fprint(w, `{"uuid":"request-1","merge_method":"squash"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"message":"Head branch was modified. Review and try the merge again."}`)
	})
	writes := mergebotgithub.NewLandWrites(client, nil, &brokerGrants{})
	var refusal *mergebot.MergeRefusal
	var notSent *mergebot.MergeNotSent
	var notApplied *mergebot.MergeNotApplied
	if _, err := writes.MergeStack(t.Context(), repo, 8, head, "", false); !errors.As(err, &notApplied) || errors.As(err, &refusal) || errors.As(err, &notSent) {
		t.Fatalf("a stack call answered 409 = %v; want a call GitHub did not act on, which the bot calls again after its wait", err)
	}
	if _, err := writes.SquashMerge(t.Context(), repo, 7, head, "", false); !errors.As(err, &refusal) || errors.As(err, &notApplied) {
		t.Fatalf("a squash answered 409 = %v; want a refusal", err)
	}
}

type refusedGrants struct{}

func (refusedGrants) Grant(context.Context, string) (brokertokens.Grant, error) {
	return brokertokens.Grant{}, errors.New("broker: GITHUB_MERGE_BOT_LAND is not granted")
}

type dialRefused struct{ next http.RoundTripper }

func (d dialRefused) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/merge-async") {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}
	}
	return d.next.RoundTrip(r)
}

func TestLandWritesTakeAStackCallThatNeverReachedGitHubAsNotSent(t *testing.T) {
	status := http.StatusProxyAuthRequired
	handle := func(w http.ResponseWriter, r *http.Request) {
		if status == http.StatusProxyAuthRequired {
			w.Header().Set("Cipher-Proxy-Forwarded", "false")
		}
		w.WriteHeader(status)
		if status == http.StatusProxyAuthRequired {
			_, _ = fmt.Fprint(w, `{"code":"GRANT_NOT_LIVE","message":"the grant this tunnel was opened with has ended"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"message":"Required status check \"merge-bot\" is expected."}`)
	}
	stack := func(writes mergebotgithub.LandWrites) error {
		_, err := writes.MergeStack(t.Context(), repo, 8, head, "", false)
		return err
	}
	var notSent *mergebot.MergeNotSent
	var refusal *mergebot.MergeRefusal
	writes := mergebotgithub.NewLandWrites(landClient(t, handle), nil, &brokerGrants{})
	if err := stack(writes); !errors.As(err, &notSent) {
		t.Fatalf("a 407 = %v; want a call never sent", err)
	}
	if err := stack(mergebotgithub.NewLandWrites(landClient(t, handle), nil, refusedGrants{})); !errors.As(err, &notSent) {
		t.Fatalf("a refused grant = %v; want a call never sent", err)
	}
	refused := landClientForApp(t, "merge-bot-tests", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("%s %s reached GitHub through a refused connection", r.Method, r.URL)
	}, githubapp.WithHTTPClient(&http.Client{Transport: dialRefused{next: http.DefaultTransport}}))
	if err := stack(mergebotgithub.NewLandWrites(refused, nil, &brokerGrants{})); !errors.As(err, &notSent) {
		t.Fatalf("a refused connection = %v; want a call never sent", err)
	}
	status = http.StatusMethodNotAllowed
	if err := stack(writes); !errors.As(err, &refusal) || errors.As(err, &notSent) {
		t.Fatalf("a 405 = %v; want a refusal", err)
	}
	status = http.StatusBadGateway
	if err := stack(writes); err == nil || errors.As(err, &refusal) || errors.As(err, &notSent) {
		t.Fatalf("a 502 = %v; want an error of unknown outcome", err)
	}
}
