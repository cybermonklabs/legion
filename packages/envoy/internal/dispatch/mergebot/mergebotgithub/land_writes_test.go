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
			// The bot's writes carry the broker's grants, so no repository-scoped token is minted.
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

// EventRuns lists ci.yaml's runs of one event at the exact commit that the bot's App started: a
// staging's push runs, with the branch each ran on, and never a run of another event, another
// commit or another actor, such as a person's push of the same commit to the same branch.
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

// The bot's commits are pushed with a token of the App WithWriterApp names, so the push runs are
// that App's: where it is not the reads' own App, a run of the writer App is kept, and a run of
// the reads' own App or of any other account is not.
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

// The bot reads a commit's root tree, its parents and when it was committed: the committer date
// of the squash commit its own merge call made is when that layer landed.
func TestLandReadsTheCommitsTreeParentsAndCommitterDate(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/git/commits/"+head {
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
			return
		}
		_, _ = fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q},"parents":[{"sha":%q}],"committer":{"name":"GitHub","email":"noreply@github.com","date":"2026-12-07T10:00:05+01:00"}}`, head, other, other)
	})
	commit, err := mergebotgithub.New(client).Commit(t.Context(), repo, head)
	if err != nil || commit.Tree != other || !reflect.DeepEqual(commit.Parents, []string{other}) || !commit.CommittedAt.Equal(time.Date(2026, 12, 7, 9, 0, 5, 0, time.UTC)) {
		t.Fatalf("commit=%+v err=%v", commit, err)
	}
}

func TestLandReadsTheReviewDecisionAtTheExactHead(t *testing.T) {
	for _, tc := range []struct{ name, head, decision, extra, want, errorText string }{
		{name: "matching head", head: head, decision: `,"reviewDecision":"REVIEW_REQUIRED"`, want: "REVIEW_REQUIRED"},
		{name: "wrong head", head: other, decision: `,"reviewDecision":"REVIEW_REQUIRED"`, errorText: "does not match the refused head"},
		{name: "partial GraphQL result", head: head, decision: `,"reviewDecision":"REVIEW_REQUIRED"`,
			extra: `,"errors":[{"message":"a field could not be read"}]`, errorText: "GitHub returned errors"},
		{name: "missing decision", head: head, errorText: "omitted the review decision"},
		{name: "no review rule", head: head, decision: `,"reviewDecision":null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Query     string
					Variables struct {
						Owner, Name string
						Number      int
					}
				}
				err := json.NewDecoder(r.Body).Decode(&request)
				if r.Method != http.MethodPost || r.URL.Path != "/graphql" || r.Header.Get("Authorization") != "Bearer read-token" ||
					err != nil || !strings.Contains(request.Query, "headRefOid reviewDecision") ||
					request.Variables.Owner != "acme" || request.Variables.Name != "widgets" || request.Variables.Number != 7 {
					t.Errorf("unexpected review request: %s %s %+v (%v)", r.Method, r.URL.Path, request, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"headRefOid":%q%s}}}%s}`, tc.head, tc.decision, tc.extra)
			})
			got, err := mergebotgithub.New(client).ReviewDecision(t.Context(), repo, 7, head)
			if got != tc.want || tc.errorText == "" && err != nil || tc.errorText != "" && (err == nil || !strings.Contains(err.Error(), tc.errorText)) {
				t.Fatalf("review decision = %q (%v), want %q (error text %q)", got, err, tc.want, tc.errorText)
			}
		})
	}
}

// The bot's merges squash and pin the tested head, under the land profile's placeholder, and the
// stack merge sends no merge_action: GitHub refuses a GitHub App the merge_queue action. A 4xx answer
// merged nothing; a 5xx leaves the merge's outcome unknown.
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
	if commit, err := writes.SquashMerge(t.Context(), repo, 7, head, false); err != nil || commit != other {
		t.Fatalf("squash merge = %q, %v", commit, err)
	}
	request, err := writes.MergeStack(t.Context(), repo, 8, head, false)
	if err != nil || request != "request-1" {
		t.Fatalf("stack merge = %q, %v", request, err)
	}
	if state, err := writes.StackMerge(t.Context(), repo, 8, request); err != nil || state.Status != mergebot.StackMergeMerged || state.Commit != other {
		t.Fatalf("stack merge result = %+v, %v", state, err)
	}
	for _, body := range bodies {
		if _, action := body["merge_action"]; action || body["merge_method"] != "squash" || body["sha"] != head || len(body) != 2 {
			t.Fatalf("merge request body %v, want squash pinned to %s and no merge_action", body, head)
		}
	}
	status = http.StatusMethodNotAllowed
	var refusal *mergebot.MergeRefusal
	if _, err := writes.SquashMerge(t.Context(), repo, 7, head, false); !errors.As(err, &refusal) {
		t.Fatalf("a 405 = %v, want a refusal", err)
	}
	status = http.StatusBadGateway
	if _, err := writes.SquashMerge(t.Context(), repo, 7, head, false); err == nil || errors.As(err, &refusal) {
		t.Fatalf("a 502 = %v, want an error of unknown outcome", err)
	}
}

// The airlock proxy answers 407 GRANT_NOT_LIVE inside a tunnel it already opened when the grant has
// ended since; GitHub saw nothing, so a merge so answered is never a refusal of GitHub's: a squash
// merge's outcome is unknown and the next step merges with a new grant, and a stack's call is one
// never sent (TestLandWritesTakeAStackCallThatNeverReachedGitHubAsNotSent). A 405 from GitHub stays
// a refusal.
func TestLandWritesTakeAnEndedGrantsProxyAnswerAsUnknown(t *testing.T) {
	status := http.StatusProxyAuthRequired
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		if status == http.StatusProxyAuthRequired {
			_, _ = fmt.Fprint(w, `{"code":"GRANT_NOT_LIVE","message":"the grant this tunnel was opened with has ended"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"message":"Required status check \"merge-bot\" is expected."}`)
	})
	writes := mergebotgithub.NewLandWrites(client, nil, &brokerGrants{})
	merges := map[string]func() error{
		"squash merge": func() error { _, err := writes.SquashMerge(t.Context(), repo, 7, head, false); return err },
		"stack merge":  func() error { _, err := writes.MergeStack(t.Context(), repo, 8, head, false); return err },
	}
	for name, merge := range merges {
		var refusal *mergebot.MergeRefusal
		status = http.StatusProxyAuthRequired
		if err := merge(); err == nil || errors.As(err, &refusal) {
			t.Fatalf("%s answered 407 GRANT_NOT_LIVE = %v; want an error of unknown outcome", name, err)
		}
		status = http.StatusMethodNotAllowed
		if err := merge(); !errors.As(err, &refusal) {
			t.Fatalf("%s answered 405 = %v; want a refusal", name, err)
		}
	}
}

// refusedGrants is a broker that grants nothing.
type refusedGrants struct{}

func (refusedGrants) Grant(context.Context, string) (brokertokens.Grant, error) {
	return brokertokens.Grant{}, errors.New("broker: GITHUB_MERGE_BOT_LAND is not granted")
}

// dialRefused refuses the connection of each merge-async call before the request is sent, as a
// refused dial to GitHub or to the airlock proxy does, and sends every other request on.
type dialRefused struct{ next http.RoundTripper }

func (d dialRefused) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/merge-async") {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}
	}
	return d.next.RoundTrip(r)
}

// A refused grant, a proxy's 407, and a refused connection before the request was sent prove
// that no request reached GitHub. A GitHub 405 is a refusal and a 502 leaves the outcome unknown.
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
		_, err := writes.MergeStack(t.Context(), repo, 8, head, false)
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
