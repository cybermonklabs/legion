package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	closeTestInstallationID = 7
	closeTestRepository     = 11
	closeTestReadToken      = "test-read-token"
	closeTestWriteToken     = "test-close-token"
)

type closeMintBody struct {
	RepositoryIDs []int64           `json:"repository_ids"`
	Repositories  []string          `json:"repositories"`
	Permissions   map[string]string `json:"permissions"`
}

func closeMintClient(t *testing.T, granted map[string]string, response map[string]any) (*Client, func() []closeMintBody) {
	t.Helper()
	server, mints := closeMintGitHub(t, granted, response)
	_, pem := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pem}, server.URL, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return client, mints
}

func cancelMintClient(t *testing.T, granted map[string]string, response map[string]any) (*CancelClient, func() []closeMintBody) {
	t.Helper()
	server, mints := closeMintGitHub(t, granted, response)
	_, pem := githubtest.Key(t)
	cancel, err := NewCancelClient(&auth.AppConfig{ID: 4242, ClientID: "Iv1.cancelclient", PEM: pem}, server.URL, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return cancel, mints
}

func closeMintGitHub(t *testing.T, granted map[string]string, response map[string]any) (*httptest.Server, func() []closeMintBody) {
	t.Helper()
	var mu sync.Mutex
	var mints []closeMintBody
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/acme/web/installation", "GET /app/installations/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": closeTestInstallationID, "permissions": granted})
		case "GET /repos/acme/web":
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("repository identity read did not use the read token")
			}
			fmt.Fprint(w, `{"id":11,"full_name":"acme/web"}`)
		case "GET /installation/repositories":
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("installation repository list did not use the read token")
			}
			fmt.Fprint(w, `{"total_count":1,"repositories":[{"id":11,"full_name":"acme/web"}]}`)
		case "GET /repos/acme/web/actions/runs/5":
			if r.Header.Get("Authorization") != "Bearer "+closeTestWriteToken {
				t.Error("the run read did not use the token the scoped mint answered")
			}
			if _, err := fmt.Fprint(w, `{"id":5,"status":"in_progress"}`); err != nil {
				t.Errorf("write run 5's read: %v", err)
			}
		case "GET /repos/acme/web/actions/workflows/ci.yaml/runs", "GET /repos/acme/web/actions/runs/5/jobs",
			"GET /repos/acme/web/actions/runs/5/attempts/1/jobs", "GET /repos/acme/web/actions/runs/5/artifacts",
			"GET /repos/acme/web/actions/artifacts":
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("an Actions listing did not use the read token")
			}
			_, _ = fmt.Fprint(w, `{"total_count":0}`)
		case "GET /repos/acme/web/pulls/1/files", "GET /repos/acme/web/commits/c0ffee/pulls":
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("a pull request listing did not use the read token")
			}
			_, _ = fmt.Fprint(w, `[]`)
		case "GET /repos/acme/web/pulls/1":
			if r.Header.Get("Authorization") != "Bearer "+closeTestReadToken {
				t.Error("the review pull read did not use the installation read token")
			}
			fmt.Fprint(w, `{"id":101,"number":1,"base":{"sha":"base","repo":{"id":11,"full_name":"acme/web"}},"head":{"sha":"head","repo":{"id":11,"full_name":"acme/web"}}}`)
		case "POST /repos/acme/web/actions/runs/5/force-cancel":
			if r.Header.Get("Authorization") != "Bearer "+closeTestWriteToken {
				t.Error("the force-cancel did not use the token the scoped mint answered")
			}
			w.WriteHeader(http.StatusAccepted)
		case "POST /app/installations/7/access_tokens":
			var mint closeMintBody
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&mint); err != nil {
				t.Errorf("decode mint body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			mints = append(mints, mint)
			mu.Unlock()
			answer := map[string]any{"token": closeTestReadToken, "expires_at": time.Now().UTC().Add(time.Hour), "permissions": mint.Permissions}
			if len(mint.RepositoryIDs) != 0 || len(mint.Repositories) != 0 {
				maps.Copy(answer, response)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(answer)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return server, func() []closeMintBody {
		mu.Lock()
		defer mu.Unlock()
		return append([]closeMintBody(nil), mints...)
	}
}

func closeMintAnswer() map[string]any {
	return map[string]any{
		"token": closeTestWriteToken, "permissions": map[string]string{"pull_requests": "write", "metadata": "read"},
		"repository_selection": "selected", "repositories": []map[string]any{{"id": closeTestRepository, "full_name": "acme/web"}},
	}
}

func TestTheCloseTokenAsksForPullRequestsWriteAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		overrides map[string]any
		noGrant   bool
		warmRead  bool
	}{
		{name: "the body names one repository and pull_requests write"},
		{name: "an answer with contents write is refused", overrides: map[string]any{
			"permissions": map[string]string{"pull_requests": "write", "metadata": "read", "contents": "write"},
		}},
		{name: "an answer for all repositories is refused", overrides: map[string]any{"repository_selection": "all"}},
		{name: "an answer for another repository is refused", overrides: map[string]any{
			"repositories": []map[string]any{{"id": 22, "full_name": "acme/other"}},
		}},
		{name: "a grant without pull_requests write mints nothing", noGrant: true},
		{name: "the read token's cache is unchanged", warmRead: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			grant := map[string]string{"contents": "write", "metadata": "read", "pull_requests": "write"}
			if row.noGrant {
				grant["pull_requests"] = "read"
			}
			answer := closeMintAnswer()
			maps.Copy(answer, row.overrides)
			client, mints := closeMintClient(t, grant, answer)
			ctx := t.Context()
			if row.warmRead {
				if got, err := client.Token(ctx, closeTestInstallationID); err != nil || got != closeTestReadToken {
					t.Fatalf("warm the read cache: token = %q, err = %v", got, err)
				}
			}
			token, expires, err := client.RepositoryPullRequestsToken(ctx, "acme", "web")
			if row.noGrant || row.overrides != nil {
				if err == nil || token != "" || !expires.IsZero() || client.TokenScope(closeTestWriteToken) != "" {
					t.Fatalf("refused token was returned or registered: token = %q, expires = %v, err = %v", token, expires, err)
				}
			} else if err != nil || token != closeTestWriteToken || !expires.After(time.Now()) || client.TokenScope(token) != InstallationScope(closeTestInstallationID) {
				t.Fatalf("close token = %q, expires = %v, err = %v, scope = %q", token, expires, err, client.TokenScope(token))
			}
			if row.warmRead {
				if got, err := client.Token(ctx, closeTestInstallationID); err != nil || got != closeTestReadToken {
					t.Fatalf("read token after close mint = %q, err = %v", got, err)
				}
			}
			if row.noGrant {
				if got := mints(); !errors.Is(err, ErrNoPullRequestsWrite) || len(got) != 0 {
					t.Fatalf("missing grant: err = %v, mints = %+v, want ErrNoPullRequestsWrite and no mint", err, got)
				}
				return
			}
			want := []closeMintBody{
				{Permissions: map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"}},
				{RepositoryIDs: []int64{closeTestRepository}, Permissions: map[string]string{"pull_requests": "write"}},
			}
			if got := mints(); !reflect.DeepEqual(got, want) {
				t.Errorf("mint bodies = %+v, want %+v", got, want)
			}
		})
	}
}

func TestDispatchMintsOnlyItsTokenSet(t *testing.T) {
	t.Parallel()
	nonMinters := map[string]bool{
		"AddIssueLabel": true, "AppIdentity": true, "AppJWTCalls": true, "ArtifactZip": true, "Branch": true, "CheckRun": true, "ClosePullRequest": true,
		"BranchRuleChecks": true, "BranchRuleset": true, "CommitOnBranch": true, "MergeBase": true,
		"CreateCheckRun": true, "CreateIssueComment": true, "DeliveryPage": true, "DeliveryPermissions": true,
		"Dir": true, "DirFiles": true, "File": true, "FileAtRefs": true, "GraphQL": true, "GraphQLTimed": true, "HasCommit": true,
		"Repository": true, "RepositoryAuthority": true, "RepositoryAuthorityREST": true,
		"CommitCheckRuns": true, "CommitCheckSuites": true, "CommitStatuses": true, "CompareCommits": true, "HeadWorkflowRuns": true, "Installation": true,
		"Installed": true, "KnownRepositoryInstallation": true, "ListInstallations": true, "ListIssueCommentsSince": true, "NewestIssueCloseEventSince": true, "PullRequestCommits": true,
		"RateBucket": true, "RateSnapshot": true, "Read": true, "ReadConditionalWithin": true, "ReadInstallations": true, "ReadLimited": true,
		"ReadListPages": true, "ReadPastHold": true, "ReadWithin": true, "Redeliver": true, "RemoveIssueLabel": true, "ScanCommitCheckRuns": true,
		"Ref": true, "RegisterInstallationToken": true, "ReportCallerHold": true, "RepositoryInstallation": true, "RequestDeadline": true,
		"SecondaryUntil": true, "SeeInstallation": true, "TokenScope": true, "UpdateCheckRunOutput": true, "WorkflowPath": true,
		"CommitTree": true, "CompleteCheckRun": true, "CheckRunsAt": true, "CheckRunAnnotationMessages": true, "CheckRunAnnotations": true,
		"CheckRunJSON": true, "CheckSuiteJSON": true, "WorkflowRunJSON": true, "WorkflowRunAttemptJSON": true,
		"WorkflowJobJSON":    true,
		"ListSuiteCheckRuns": true, "StatusContextJSON": true, "CommitStatusList": true,
		"AppID": true, "GitCommit": true, "SquashMergePullRequest": true, "MergePullRequestAsync": true, "MergeRequestStatus": true,
		"JoinedComponentContentPreserved": true, "JoinedComponentPreserved": true, "ProtectedMergeCandidate": true,
	}
	noActionsItems := func([]byte) (int, int, error) { return 0, 0, nil }
	minting := []struct {
		name               string
		permission, access string
		call               func(context.Context, *Client) error
	}{
		{"Token", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.Token(ctx, closeTestInstallationID)
			return err
		}},
		{"RepositoryToken", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.RepositoryToken(ctx, "acme", "web")
			return err
		}},
		{"RepositoryTokenWithStatuses", "", "", func(ctx context.Context, c *Client) error {
			_, _, err := c.RepositoryTokenWithStatuses(ctx, "acme", "web")
			return err
		}},
		{"RepositoryTokenGrants", "", "", func(ctx context.Context, c *Client) error {
			_, _, err := c.RepositoryTokenGrants(ctx, "acme", "web")
			return err
		}},
		{"RepositoryPullRequestsToken", "pull_requests", "write", func(ctx context.Context, c *Client) error {
			_, _, err := c.RepositoryPullRequestsToken(ctx, "acme", "web")
			return err
		}},
		{"RepositoryChecksToken", "checks", "write", func(ctx context.Context, c *Client) error {
			_, _, err := c.RepositoryChecksToken(ctx, "acme", "web")
			return err
		}},
		{"RepositoryContentsToken", "contents", "read", func(ctx context.Context, c *Client) error {
			_, _, err := c.RepositoryContentsToken(ctx, "acme", "web")
			return err
		}},
		{"RepositoryContentsAccess", "contents", "read", func(ctx context.Context, c *Client) error {
			_, id, err := c.RepositoryContentsAccess(ctx, "acme", "web")
			if err == nil && id != closeTestRepository {
				err = fmt.Errorf("scoped review access proved repository %d, want %d", id, closeTestRepository)
			}
			return err
		}},
		{"ReadReviewPullBase", "", "", func(ctx context.Context, c *Client) error {
			base, err := c.ReadReviewPullBase(ctx, "acme", "web", closeTestRepository, 101, 1, "head")
			if err == nil && base != "base" {
				err = fmt.Errorf("review pull base = %q, want base", base)
			}
			return err
		}},
		{"CheckSource", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.CheckSource(ctx, "acme", "web")
			return err
		}},
		{"ListInstallationRepositoriesByID", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.ListInstallationRepositoriesByID(ctx, closeTestInstallationID)
			return err
		}},
		{"ReadInstallationRepositoriesByID", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.ReadInstallationRepositoriesByID(ctx, closeTestInstallationID)
			return err
		}},
		{"ListWorkflowRuns", "", "", func(ctx context.Context, c *Client) error {
			_, err := c.ListWorkflowRuns(ctx, "acme", "web", "ci.yaml", "", time.Time{}, time.Time{}, 0, -1, nil, nil, noActionsItems)
			return err
		}},
		{"ListWorkflowRunsAtHead", "", "", func(ctx context.Context, c *Client) error {
			return c.ListWorkflowRunsAtHead(ctx, "acme", "web", "ci.yaml", "merge_group", "c0ffee", nil, noActionsItems)
		}},
		{"ListWorkflowRunJobs", "", "", func(ctx context.Context, c *Client) error {
			return c.ListWorkflowRunJobs(ctx, "acme", "web", 5, 100, nil, noActionsItems)
		}},
		{"ListWorkflowRunJobsOfEveryAttempt", "", "", func(ctx context.Context, c *Client) error {
			return c.ListWorkflowRunJobsOfEveryAttempt(ctx, "acme", "web", 5, 100, nil, noActionsItems)
		}},
		{"ListWorkflowRunAttemptJobs", "", "", func(ctx context.Context, c *Client) error {
			return c.ListWorkflowRunAttemptJobs(ctx, "acme", "web", 5, 1, 100, nil, noActionsItems)
		}},
		{"ListWorkflowRunArtifacts", "", "", func(ctx context.Context, c *Client) error {
			return c.ListWorkflowRunArtifacts(ctx, "acme", "web", 5, "", 100, nil, noActionsItems)
		}},
		{"ListPullRequestFiles", "", "", func(ctx context.Context, c *Client) error {
			return c.ListPullRequestFiles(ctx, "acme", "web", 1, 100, 1, nil, func([]byte) error { return nil })
		}},
		{"ListCommitPullRequests", "", "", func(ctx context.Context, c *Client) error {
			return c.ListCommitPullRequests(ctx, "acme", "web", "c0ffee", 1, nil, func([]byte) error { return nil })
		}},
	}
	cancelRead := closeMintBody{Repositories: []string{"web"}, Permissions: map[string]string{"actions": "read", "contents": "read"}}
	cancelWrite := closeMintBody{Repositories: []string{"web"}, Permissions: map[string]string{"actions": "write"}}
	cancelMinting := []struct {
		name   string
		scoped closeMintBody
		call   func(context.Context, *CancelClient) error
	}{
		{"ReadToken", cancelRead, func(ctx context.Context, c *CancelClient) error {
			_, err := c.ReadToken(ctx, "acme", "web")
			return err
		}},
		{"WriteToken", cancelWrite, func(ctx context.Context, c *CancelClient) error {
			_, err := c.WriteToken(ctx, "acme", "web")
			return err
		}},
		{"Read", cancelRead, func(ctx context.Context, c *CancelClient) error {
			_, status, _, err := c.Read(ctx, "acme", "web", "/repos/acme/web/actions/runs/5", "")
			if err == nil && status != http.StatusOK {
				err = fmt.Errorf("the run read answered %d", status)
			}
			return err
		}},
		{"ReadListPages", cancelRead, func(ctx context.Context, c *CancelClient) error {
			return c.ReadListPages(ctx, "acme", "web", "/repos/acme/web/actions/runs/5", 10, nil, func([]byte, int) (bool, error) {
				return false, nil
			})
		}},
		{"ForceCancel", cancelWrite, func(ctx context.Context, c *CancelClient) error {
			status, err := c.ForceCancel(ctx, "acme", "web", 5)
			if err == nil && status != http.StatusAccepted {
				err = fmt.Errorf("the force-cancel answered %d", status)
			}
			return err
		}},
	}
	mintNames := make(map[string]bool, len(minting))
	for _, row := range minting {
		mintNames[row.name] = true
	}
	clientType := reflect.TypeFor[*Client]()
	for method := range clientType.Methods() {
		if mintNames[method.Name] == nonMinters[method.Name] {
			t.Errorf("classify exported method %s exactly once in the token inventory", method.Name)
		}
	}
	cancelMintNames := make(map[string]bool, len(cancelMinting))
	for _, row := range cancelMinting {
		cancelMintNames[row.name] = true
	}
	for method := range reflect.TypeFor[*CancelClient]().Methods() {
		if !cancelMintNames[method.Name] {
			t.Errorf("classify exported method CancelClient.%s exactly once in the token inventory", method.Name)
		}
	}

	grant := map[string]string{"actions": "write", "administration": "write", "checks": "write", "contents": "write", "metadata": "read", "pull_requests": "write", "statuses": "write"}
	read := closeMintBody{Permissions: make(map[string]string)}
	for name := range readPermissions {
		if grant[name] == "read" || grant[name] == "write" {
			read.Permissions[name] = "read"
		}
	}
	for _, row := range minting {
		t.Run(row.name, func(t *testing.T) {
			answer := closeMintAnswer()
			if row.permission != "" {
				answer["permissions"] = map[string]string{row.permission: row.access, "metadata": "read"}
			}
			client, mints := closeMintClient(t, grant, answer)
			if err := row.call(t.Context(), client); err != nil {
				t.Fatal(err)
			}
			want := []closeMintBody{read}
			if row.permission != "" {
				want = append(want, closeMintBody{RepositoryIDs: []int64{closeTestRepository}, Permissions: map[string]string{row.permission: row.access}})
			}
			if got := mints(); !reflect.DeepEqual(got, want) {
				t.Errorf("mint bodies = %+v, want %+v", got, want)
			}
		})
	}
	for _, row := range cancelMinting {
		t.Run("CancelClient."+row.name, func(t *testing.T) {
			answer := closeMintAnswer()
			permissions := maps.Clone(row.scoped.Permissions)
			permissions["metadata"] = "read"
			answer["permissions"] = permissions
			cancel, mints := cancelMintClient(t, grant, answer)
			if err := row.call(t.Context(), cancel); err != nil {
				t.Fatal(err)
			}
			if got, want := mints(), []closeMintBody{row.scoped}; !reflect.DeepEqual(got, want) {
				t.Errorf("mint bodies = %+v, want %+v", got, want)
			}
		})
	}
}
