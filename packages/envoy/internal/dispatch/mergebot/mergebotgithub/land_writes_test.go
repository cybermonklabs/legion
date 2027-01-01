package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	runs, err := mergebotgithub.New(client).EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent)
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
	runs, err := mergebotgithub.New(main).WithWriterApp(5341240, "legion-implementer").EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent)
	if err != nil || len(runs) != 1 || runs[0].ID != 702 {
		t.Fatalf("runs=%+v err=%v; want run 702 alone, the writer App's", runs, err)
	}
}

func TestEventRunsKeepsTheOriginalAttemptAfterARerun(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/workflows/ci.yaml/runs":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":701,"head_sha":%q,"event":"push","status":"in_progress","run_attempt":2,"actor":{"login":"merge-bot-tests[bot]"}}]}`, head)
		case "/repos/acme/widgets/actions/runs/701/attempts/1":
			_, _ = fmt.Fprintf(w, `{"id":701,"head_sha":%q,"status":"completed","conclusion":"failure","run_attempt":1}`, head)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
		}
	})
	runs, err := mergebotgithub.New(client).EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent)
	if err != nil || len(runs) != 1 || runs[0].ID != 701 || !runs[0].Completed || runs[0].Attempt != 1 || runs[0].Conclusion != "failure" {
		t.Fatalf("runs=%+v err=%v", runs, err)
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
			_, _ = fmt.Fprint(w, `{"status":"pending","details":{"message":"Merge request enqueued.","uuid":"request-1","merge_method":"squash","merge_action":"default"}}`)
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

func TestLandWritesClassifyAnEndedGrantsProxyRefusalAsNotSent(t *testing.T) {
	status := http.StatusProxyAuthRequired
	forwarded := "false"
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if status == http.StatusProxyAuthRequired && forwarded != "" {
			w.Header().Set("Cipher-Proxy-Forwarded", forwarded)
		}
		w.WriteHeader(status)
		if status == http.StatusProxyAuthRequired {
			_, _ = fmt.Fprint(w, `{"code":"GRANT_NOT_LIVE","message":"the grant this tunnel was opened with has ended"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"message":"Required status check \"merge-bot\" is expected."}`)
	})
	writes := mergebotgithub.NewLandWrites(client, nil, &brokerGrants{})
	merges := map[string]func() error{
		"squash merge": func() error { _, err := writes.SquashMerge(t.Context(), repo, 7, head, "", false); return err },
		"stack merge":  func() error { _, err := writes.MergeStack(t.Context(), repo, 8, head, "", false); return err },
		"stack create": func() error { _, err := writes.CreateStack(t.Context(), repo, []int{7, 8}, false); return err },
		"stack add":    func() error { return writes.AddToStack(t.Context(), repo, 9, []int{8}, false) },
	}
	for name, merge := range merges {
		var refusal *mergebot.MergeRefusal
		var notSent *mergebot.MergeNotSent
		status = http.StatusProxyAuthRequired
		if err := merge(); !errors.As(err, &notSent) || errors.As(err, &refusal) {
			t.Fatalf("%s answered 407 GRANT_NOT_LIVE = %v; want a request never sent", name, err)
		}
		status = http.StatusMethodNotAllowed
		if err := merge(); !errors.As(err, &refusal) || errors.As(err, &notSent) {
			t.Fatalf("%s answered 405 = %v; want a refusal", name, err)
		}
	}
	status = http.StatusProxyAuthRequired
	for _, forwarded = range []string{"unknown", "true", ""} {
		var refusal *mergebot.MergeRefusal
		var notSent *mergebot.MergeNotSent
		if err := merges["squash merge"](); err == nil || errors.As(err, &notSent) || errors.As(err, &refusal) {
			t.Errorf("direct 407 with Cipher-Proxy-Forwarded %q = %v; want unknown outcome", forwarded, err)
		}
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

// TestLandWritesMakeAndReadAPullRequestsStack reads the open stack that holds a pull request, with
// its open layers that have not merged, bottom first, and none where GitHub lists no open stack;
// makes a stack and adds layers to one with GitHub's pull request numbers, bottom first; takes
// GitHub's refusal of either call as a refusal; and takes a 409 to either call as an outcome the
// bot reads again, neither a refusal nor a call that never reached GitHub.
func TestLandWritesMakeAndReadAPullRequestsStack(t *testing.T) {
	var answer string
	var bodies []string
	status := http.StatusOK
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/stacks" && r.URL.Query().Get("pull_request") == "8":
			_, _ = fmt.Fprint(w, answer)
		case r.Method == http.MethodPost && (r.URL.Path == "/repos/acme/widgets/stacks" || r.URL.Path == "/repos/acme/widgets/stacks/12/add"):
			var body strings.Builder
			_, _ = io.Copy(&body, r.Body)
			bodies = append(bodies, r.URL.Path+" "+body.String())
			w.WriteHeader(status)
			if status >= http.StatusBadRequest {
				_, _ = fmt.Fprint(w, `{"message":"Pull request #8 is already part of a stack"}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"number":12,"base":{"ref":"main"},"open":true,"pull_requests":[]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	writes := mergebotgithub.NewLandWrites(client, storetest.Open(t).Pool, &brokerGrants{})
	layer := func(n int, state, merged string) string {
		return fmt.Sprintf(`{"number":%d,"state":%q,"merged_at":%s}`, n, state, merged)
	}
	for _, row := range []struct {
		name, answer string
		want         mergebot.GitHubStack
	}{
		{"no stack", `[]`, mergebot.GitHubStack{}},
		{"an open stack whose lowest layer merged", `[{"number":12,"base":{"ref":"main"},"open":true,"pull_requests":[` +
			layer(7, "closed", `"2027-01-01T00:00:00Z"`) + "," + layer(8, "open", "null") + "," + layer(9, "open", "null") + `]}]`,
			mergebot.GitHubStack{Number: 12, Trunk: "main", Open: []int{8, 9}, Merged: []int{7}}},
		{"a closed stack", `[{"number":12,"base":{"ref":"main"},"open":false,"pull_requests":[` + layer(8, "open", "null") + `]}]`,
			mergebot.GitHubStack{}},
	} {
		answer = row.answer
		if got, err := writes.StackOf(t.Context(), repo, 8); err != nil || !reflect.DeepEqual(got, row.want) {
			t.Fatalf("%s: the stack of #8 = %+v, %v; want %+v", row.name, got, err, row.want)
		}
	}
	for _, response := range []string{
		`null`,
		`[{"number":12,"base":{"ref":"main"},"pull_requests":[` + layer(8, "open", "null") + `]}]`,
		`[{"number":12,"open":true,"pull_requests":[` + layer(8, "open", "null") + `]}]`,
		`[{"number":12,"base":{"ref":"main"},"open":true,"pull_requests":[{"number":8}]}]`,
		`[{"number":12,"base":{"ref":"main"},"open":true,"pull_requests":[` + layer(8, "closed", "null") + "," + layer(8, "open", "null") + `]}]`,
		`[{"number":12,"base":{"ref":"main"},"open":true,"pull_requests":[` + layer(9, "open", "null") + `]}]`,
	} {
		answer = response
		if got, err := writes.StackOf(t.Context(), repo, 8); err == nil {
			t.Errorf("stack lookup with response %s = %+v, want a read error", response, got)
		}
	}
	status = http.StatusCreated
	if stack, err := writes.CreateStack(t.Context(), repo, []int{7, 8}, false); err != nil || stack != 12 {
		t.Fatalf("make a stack = %d, %v; want stack 12", stack, err)
	}
	status = http.StatusOK
	if err := writes.AddToStack(t.Context(), repo, 12, []int{9}, false); err != nil {
		t.Fatalf("add to stack 12: %v", err)
	}
	if want := []string{`/repos/acme/widgets/stacks {"pull_requests":[7,8]}`, `/repos/acme/widgets/stacks/12/add {"pull_requests":[9]}`}; !reflect.DeepEqual(bodies, want) {
		t.Fatalf("the stack calls sent %q, want %q", bodies, want)
	}
	status = http.StatusUnprocessableEntity
	var refusal *mergebot.MergeRefusal
	if _, err := writes.CreateStack(t.Context(), repo, []int{7, 8}, false); !errors.As(err, &refusal) || !strings.Contains(refusal.Reason, "already part of a stack") {
		t.Fatalf("a 422 to make a stack = %v; want GitHub's refusal", err)
	}
	if err := writes.AddToStack(t.Context(), repo, 12, []int{9}, false); !errors.As(err, &refusal) {
		t.Fatalf("a 422 to add to a stack = %v; want GitHub's refusal", err)
	}
	status = http.StatusConflict
	var notSent *mergebot.MergeNotSent
	if _, err := writes.CreateStack(t.Context(), repo, []int{7, 8}, false); err == nil || errors.As(err, &refusal) || errors.As(err, &notSent) {
		t.Errorf("a 409 to make a stack = %v; want an outcome to read again, neither a refusal nor a call never sent", err)
	}
	if err := writes.AddToStack(t.Context(), repo, 12, []int{9}, false); err == nil || errors.As(err, &refusal) || errors.As(err, &notSent) {
		t.Errorf("a 409 to add to a stack = %v; want an outcome to read again, neither a refusal nor a call never sent", err)
	}
}
