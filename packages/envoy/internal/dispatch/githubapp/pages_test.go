package githubapp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWorkflowPathReadsGitHubsPathAndPreservesErrors(t *testing.T) {
	t.Parallel()
	const token = "ghs_test"
	for _, row := range []struct {
		name, body, want string
		status           int
	}{
		{"found", `{"id":1,"name":"Deploy","path":".github/workflows/Deploy.yml","state":"active"}`, ".github/workflows/Deploy.yml", http.StatusOK},
		{"missing", `{"message":"Not Found"}`, "", http.StatusNotFound},
		{"unavailable", `{"message":"Try again later"}`, "", http.StatusBadGateway},
		{"limited", `{"message":"API rate limit exceeded"}`, "", http.StatusTooManyRequests},
		{"no path", `{"id":1}`, "", http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.EscapedPath() != "/repos/acme/widgets/actions/workflows/.github%2Fworkflows%2Fdeploy.yml" ||
					r.Header.Get("Authorization") != "Bearer "+token {
					githubtest.Unexpected(t, w, r)
					return
				}
				if row.status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "60")
				}
				w.WriteHeader(row.status)
				fmt.Fprint(w, row.body)
			}})
			_, pem := githubtest.Key(t)
			client, err := New(&auth.AppConfig{ClientID: "Iv1.test", PEM: pem}, base)
			if err != nil {
				t.Fatal(err)
			}
			client.RegisterInstallationToken(token, 7, time.Now().Add(time.Hour))
			var counter RequestCounter
			got, err := client.WorkflowPath(counter.Observe(t.Context(), "acme/widgets"), token, "acme", "widgets", ".github/workflows/deploy.yml")
			if got != row.want {
				t.Errorf("WorkflowPath = %q, want %q", got, row.want)
			}
			switch row.name {
			case "found":
				if err != nil {
					t.Errorf("WorkflowPath: %v", err)
				}
			case "limited":
				if limited, ok := AsRateLimit(err); !ok || limited.Status != row.status {
					t.Errorf("WorkflowPath error = %v, want a GitHub rate limit", err)
				}
			case "no path":
				if err == nil {
					t.Error("WorkflowPath accepted a response without a path")
				}
			default:
				if refusal, ok := errors.AsType[*StatusError](err); !ok || refusal.Status != row.status ||
					!strings.Contains(err.Error(), "GET "+base+"/repos/acme/widgets/actions/workflows/") ||
					!strings.Contains(err.Error(), row.body) {
					t.Errorf("WorkflowPath error = %v, want a shown GitHub %d refusal", err, row.status)
				}
			}
			wantCount := RequestCount{Endpoint: "GET /repos/{owner}/{repo}/actions/workflows/{workflow}", Repository: "acme/widgets", Installation: "7", Answer: row.status, Count: 1}
			if counts := counter.Counts(); len(counts) != 1 || counts[0] != wantCount {
				t.Errorf("request counts = %+v, want %+v", counts, wantCount)
			}
		})
	}
}

func TestEveryListingReadsTheNextPageItsLinkNames(t *testing.T) {
	ctx := t.Context()
	const repoPath = "/repos/acme/widgets"
	const commitPath = repoPath + "/commits/c0ffee"
	const runPath = repoPath + "/actions/runs/7"
	const closeEventsPath = repoPath + "/issues/7/events"
	now := time.Now().UTC().Truncate(time.Second)
	actions := func(body []byte) (int, int, error) {
		var answer struct {
			Items []json.RawMessage `json:"items"`
			Total int               `json:"total_count"`
		}
		err := json.Unmarshal(body, &answer)
		return len(answer.Items), answer.Total, err
	}
	countActionsItems := func(list func(ActionsPageDecode) error) (int, error) {
		var items int
		err := list(func(body []byte) (int, int, error) {
			count, total, err := actions(body)
			items += count
			return count, total, err
		})
		return items, err
	}
	for _, row := range []struct {
		name, path, first, second string
		list                      func(*Client) (int, error)
	}{
		{"installations", "/app/installations", `[{"id":1}]`, `[{"id":2}]`, func(c *Client) (int, error) {
			items, err := c.ListInstallations(ctx)
			return len(items), err
		}},
		{"ReadInstallations", "/app/installations", `[{"id":1}]`, `[{"id":2}]`, func(c *Client) (int, error) {
			items, err := c.ReadInstallations(ctx)
			return len(items), err
		}},
		{"installation repositories", "/installation/repositories", `{"repositories":[{"full_name":"acme/one"}]}`, `{"repositories":[{"full_name":"acme/two"}]}`, func(c *Client) (int, error) {
			items, err := c.ListInstallationRepositoriesByID(ctx, 7)
			return len(items), err
		}},
		{"ReadInstallationRepositoriesByID", "/installation/repositories", `{"repositories":[{"full_name":"acme/one"}]}`, `{"repositories":[{"full_name":"acme/two"}]}`, func(c *Client) (int, error) {
			items, err := c.ReadInstallationRepositoriesByID(ctx, 7)
			return len(items), err
		}},
		{"check runs", commitPath + "/check-runs", string(recordedPageBody(t, "link-pages-1.txt")), string(recordedPageBody(t, "link-pages-2.txt")), func(c *Client) (int, error) {
			items, err := c.CommitCheckRuns(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
			return len(items), err
		}},
		{"ScanCommitCheckRuns", commitPath + "/check-runs", `{"check_runs":[{"id":1,"name":"one","status":"queued"}]}`, `{"check_runs":[{"id":2,"name":"two","status":"completed"}]}`, func(c *Client) (int, error) {
			var items int
			err := c.ScanCommitCheckRuns(ctx, "token", "acme", "widgets", "c0ffee", 100, func(page []github.CheckRun) {
				items += len(page)
			})
			return items, err
		}},
		{"check suites", commitPath + "/check-suites", `{"check_suites":[{"id":1,"status":"completed"}]}`, `{"check_suites":[{"id":2,"status":"queued"}]}`, func(c *Client) (int, error) {
			items, err := c.CommitCheckSuites(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
			return len(items), err
		}},
		{"commit statuses", commitPath + "/status", `{"statuses":[{"id":1,"context":"one","state":"success"}]}`, `{"statuses":[{"id":2,"context":"two","state":"pending"}]}`, func(c *Client) (int, error) {
			items, err := c.CommitStatuses(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
			return len(items), err
		}},
		{"CommitStatusList", commitPath + "/statuses", `[{"id":1,"context":"one","state":"success"}]`, `[{"id":2,"context":"two","state":"pending"}]`, func(c *Client) (int, error) {
			items, _, err := c.CommitStatusList(ctx, "token", "acme", "widgets", "c0ffee", nil, 10, nil)
			return len(items), err
		}},
		{"ListSuiteCheckRuns", repoPath + "/check-suites/9001/check-runs", `{"total_count":2,"check_runs":[{"id":1}]}`, `{"total_count":2,"check_runs":[{"id":2}]}`, func(c *Client) (int, error) {
			var items int
			err := c.ListSuiteCheckRuns(ctx, "token", "acme", "widgets", 9001, 30, func(body []byte, status int, err error) (bool, error) {
				if err != nil || status != http.StatusOK {
					return false, fmt.Errorf("a page of the suite's runs answered %d: %v", status, err)
				}
				var page struct {
					Runs []json.RawMessage `json:"check_runs"`
				}
				err = json.Unmarshal(body, &page)
				items += len(page.Runs)
				return false, err
			})
			return items, err
		}},
		{"workflow runs of a head commit", repoPath + "/actions/runs", `{"workflow_runs":[{"id":1,"check_suite_id":11,"event":"push"}]}`, `{"workflow_runs":[{"id":2,"check_suite_id":12,"event":"pull_request"}]}`, func(c *Client) (int, error) {
			items, err := c.HeadWorkflowRuns(ctx, "token", "acme", "widgets", "c0ffee", 10, nil)
			return len(items), err
		}},
		{"workflow runs", repoPath + "/actions/workflows/deploy.yml/runs", `{"items":[1],"total_count":2}`, `{"items":[2],"total_count":2}`, func(c *Client) (int, error) {
			return c.ListWorkflowRuns(ctx, "acme", "widgets", "deploy.yml", "", now, now, 0, -1, nil, nil, actions)
		}},
		{"workflow runs of one event", repoPath + "/actions/workflows/ci.yaml/runs", `{"items":[1],"total_count":2}`, `{"items":[2],"total_count":2}`, func(c *Client) (int, error) {
			return c.ListWorkflowRuns(ctx, "acme", "widgets", "ci.yaml", "merge_group", now, now, 0, -1, nil, nil, actions)
		}},
		{"workflow runs at a head", repoPath + "/actions/workflows/ci.yaml/runs", `{"items":[1],"total_count":2}`, `{"items":[2],"total_count":2}`, func(c *Client) (int, error) {
			return countActionsItems(func(decode ActionsPageDecode) error {
				return c.ListWorkflowRunsAtHead(ctx, "acme", "widgets", "ci.yaml", "merge_group", "c0ffee", nil, decode)
			})
		}},
		{"pull request files", repoPath + "/pulls/7/files", `[{"filename":"one"}]`, `[{"filename":"two"}]`, func(c *Client) (int, error) {
			var items int
			err := c.ListPullRequestFiles(ctx, "acme", "widgets", 7, 100, 30, nil, func(body []byte) error {
				var files []json.RawMessage
				err := json.Unmarshal(body, &files)
				items += len(files)
				return err
			})
			return items, err
		}},
		{"commit pull requests", commitPath + "/pulls", `[{"number":1}]`, `[{"number":2}]`, func(c *Client) (int, error) {
			var items int
			err := c.ListCommitPullRequests(ctx, "acme", "widgets", "c0ffee", 10, nil, func(body []byte) error {
				var pulls []json.RawMessage
				err := json.Unmarshal(body, &pulls)
				items += len(pulls)
				return err
			})
			return items, err
		}},
		{"cancellation workflow runs", repoPath + "/actions/workflows/ci.yaml/runs", `{"items":[1],"total_count":2}`, `{"items":[2],"total_count":2}`, func(c *Client) (int, error) {
			app := c.app
			app.ID = 42
			cancel, err := NewCancelClient(&app, c.base)
			if err != nil {
				return 0, err
			}
			var items int
			err = cancel.ReadListPages(ctx, "acme", "widgets", repoPath+"/actions/workflows/ci.yaml/runs?event=merge_group", 10, nil, func(body []byte, _ int) (bool, error) {
				count, _, err := actions(body)
				items += count
				return false, err
			})
			return items, err
		}},
		{"run jobs", runPath + "/jobs", `{"items":[1],"total_count":2}`, `{"items":[2],"total_count":2}`, func(c *Client) (int, error) {
			return countActionsItems(func(decode ActionsPageDecode) error {
				return c.ListWorkflowRunJobs(ctx, "acme", "widgets", 7, 40, nil, decode)
			})
		}},
		{"attempt jobs", runPath + "/attempts/2/jobs", `{"items":[1],"total_count":2}`, `{"items":[2],"total_count":2}`, func(c *Client) (int, error) {
			return countActionsItems(func(decode ActionsPageDecode) error {
				return c.ListWorkflowRunAttemptJobs(ctx, "acme", "widgets", 7, 2, 40, nil, decode)
			})
		}},
		{"run artifacts", runPath + "/artifacts", `{"items":[1],"total_count":2}`, `{"items":[2],"total_count":2}`, func(c *Client) (int, error) {
			return countActionsItems(func(decode ActionsPageDecode) error {
				return c.ListWorkflowRunArtifacts(ctx, "acme", "widgets", 7, "", 100, nil, decode)
			})
		}},
		{"CheckRunsAt", commitPath + "/check-runs", `{"total_count":2,"check_runs":[{"id":1,"name":"ci-ok","head_sha":"c0ffee"}]}`, `{"total_count":2,"check_runs":[{"id":2,"name":"ci-ok","head_sha":"c0ffee"}]}`, func(c *Client) (int, error) {
			runs, err := c.CheckRunsAt(ctx, "test-installation-token", "acme", "widgets", "c0ffee", "ci-ok")
			return len(runs), err
		}},
		{"CheckRunAnnotationMessages", repoPath + "/check-runs/7/annotations", `[{"message":"one"}]`, `[{"message":"two"}]`, func(c *Client) (int, error) {
			messages, err := c.CheckRunAnnotationMessages(ctx, "test-installation-token", "acme", "widgets", 7)
			return len(messages), err
		}},
		{"pull request commits", repoPath + "/pulls/7/commits", `[{"sha":"one","commit":{"message":"one"}}]`, `[{"sha":"two","commit":{"message":"two"}}]`, func(c *Client) (int, error) {
			list, err := c.PullRequestCommits(ctx, "acme", "widgets", 7, 5, 16<<20, func(context.Context) (string, error) { return "token", nil }, nil)
			return len(list.Messages), err
		}},
		{"compared commits", repoPath + "/compare/main...c0ffee", `{"total_commits":2,"commits":[{"sha":"one","commit":{"message":"one"}}]}`, `{"total_commits":2,"commits":[{"sha":"two","commit":{"message":"two"}}]}`, func(c *Client) (int, error) {
			list, err := c.CompareCommits(ctx, "acme", "widgets", "main", "c0ffee", 100, 10_000, 1, 16<<20, func(context.Context) (string, error) { return "token", nil }, nil, nil)
			return len(list.Messages), err
		}},
		{"branch rules", repoPath + "/rules/branches/main", `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"one"}]}}]`, `[{"type":"code_scanning","parameters":{"code_scanning_tools":[{"tool":"two"}]}}]`, func(c *Client) (int, error) {
			result, err := c.BranchRuleChecks(ctx, "token", "acme", "widgets", "main", 10, "", nil, nil)
			return len(result.Required), err
		}},
		{"webhook deliveries", "/app/hook/deliveries", fmt.Sprintf(`[{"id":1,"delivered_at":%q}]`, now.Format(time.RFC3339)), fmt.Sprintf(`[{"id":2,"delivered_at":%q}]`, now.Format(time.RFC3339)), func(c *Client) (int, error) {
			first, err := c.DeliveryPage(ctx, "")
			if err != nil {
				return len(first.Attempts), err
			}
			second, err := c.DeliveryPage(ctx, first.Next)
			return len(first.Attempts) + len(second.Attempts), err
		}},
		{"ListIssueCommentsSince", repoPath + "/issues/7/comments", `[{"id":1,"body":"one"}]`, `[{"id":2,"body":"two"}]`, func(c *Client) (int, error) {
			items, err := c.ListIssueCommentsSince(ctx, "test-installation-token", "acme", "widgets", 7, now)
			return len(items), err
		}},
		{"NewestIssueCloseEventSince", closeEventsPath, `[]`, fmt.Sprintf(`[{"event":"reopened","created_at":%q}]`, now.Format(time.RFC3339)), func(c *Client) (int, error) {
			_, found, err := c.NewestIssueCloseEventSince(ctx, "test-installation-token", "acme", "widgets", 7, now, func(IssueEvent) bool { return true })
			if found {
				return 1, err
			}
			return 0, err
		}},
		{"ReadListPages", commitPath + "/check-runs", `{"items":[1],"total_count":2}`, `{"items":[2],"total_count":2}`, func(c *Client) (int, error) {
			var items int
			err := c.ReadListPages(ctx, "test-installation-token", commitPath+"/check-runs?filter=all", 100, 10, PollResponseLimit, nil, func(body []byte) (bool, error) {
				count, _, err := actions(body)
				items += count
				return false, err
			})
			return items, err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var calls atomic.Int32
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case repoPath + "/installation", "/app/installations/7":
					if row.name == "cancellation workflow runs" {
						_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"actions":"read","contents":"read","metadata":"read"}}`)
						return
					}
					_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"actions":"read","metadata":"read"}}`)
				case "/app/installations/7/access_tokens":
					w.WriteHeader(http.StatusCreated)
					if row.name == "cancellation workflow runs" {
						_, _ = fmt.Fprintf(w, `{"token":"test-installation-token","expires_at":%q,"permissions":{"actions":"read","contents":"read","metadata":"read"},"repository_selection":"selected","repositories":[{"id":11,"full_name":"acme/widgets"}]}`, now.Add(time.Hour).Format(time.RFC3339))
						return
					}
					_, _ = fmt.Fprintf(w, `{"token":"test-installation-token","expires_at":%q}`, now.Add(time.Hour).Format(time.RFC3339))
				case row.path:
					q := r.URL.Query()
					cursor := row.name == "webhook deliveries"
					backward := row.path == closeEventsPath
					if backward && q.Get("per_page") != "100" {
						t.Errorf("issue events request per_page = %q, want 100", q.Get("per_page"))
					}
					switch calls.Add(1) {
					case 1:
						if page := q.Get("page"); page != "" && (backward || page != "1") {
							t.Errorf("first request page = %q", page)
						}
						switch {
						case cursor:
							q.Set("cursor", "v1_7+next")
							w.Header().Set("Link", fmt.Sprintf(`<%s?%s>; rel="next"`, githubtest.URL(r, row.path), q.Encode()))
						case backward:
							w.Header().Set("Link", fmt.Sprintf(`<%s?page=7>; rel="last"`, githubtest.URL(r, row.path)))
						case row.name == "check runs":
							q.Set("page", "7")
							w.Header().Set("Link", fmt.Sprintf(`<%s?%s>; rel="next"`, githubtest.URL(r, "/repositories/123/commits/c0ffee/check-runs"), q.Encode()))
						case row.name == "cancellation workflow runs":
							q.Set("page", "2")
							w.Header().Set("Link", fmt.Sprintf(`<%s?%s>; rel="next"`, githubtest.URL(r, "/repositories/11/actions/workflows/ci.yaml/runs"), q.Encode()))
						default:
							githubtest.LinkNextPage(w, r, 7)
						}
						_, _ = fmt.Fprint(w, row.first)
					case 2:
						nextPage := "7"
						if row.name == "cancellation workflow runs" {
							nextPage = "2"
						}
						if row.name == "compared commits" {
							nextPage = "2"
						}
						if cursor && q.Get("cursor") != "v1_7+next" || !cursor && q.Get("page") != nextPage {
							t.Errorf("second request query = %s, want the page or cursor from Link", r.URL.RawQuery)
						}
						if backward {
							w.Header().Set("Link", fmt.Sprintf(`<%[1]s?page=3>; rel="prev", <%[1]s?page=1>; rel="first"`, githubtest.URL(r, row.path)))
						}
						_, _ = fmt.Fprint(w, row.second)
					case 3:
						if !backward || q.Get("page") != "3" {
							githubtest.Unexpected(t, w, r)
							return
						}
						_, _ = fmt.Fprintf(w, `[{"event":"closed","created_at":%q}]`, now.Format(time.RFC3339))
					default:
						githubtest.Unexpected(t, w, r)
					}
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			client := pageTestClient(t, base)
			items, err := row.list(client)
			wantItems, wantCalls := 2, int32(2)
			switch row.name {
			case "check runs":
				wantItems = 4
			case "NewestIssueCloseEventSince":
				wantItems, wantCalls = 1, 3
			}
			if got := calls.Load(); err != nil || items != wantItems || got != wantCalls {
				t.Fatalf("listing returned %d items after %d pages: %v; want %d items from %d pages", items, got, err, wantItems, wantCalls)
			}
		})
	}
}

// A Link relation whose page number or cursor go-github cannot read fails the listing: ending
// there would hand on the pages read so far as the whole listing.
func TestALinkWhosePageGoGitHubCannotReadFailsTheListing(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	const comments = "/repos/acme/widgets/issues/7/comments"
	const deliveries = "/app/hook/deliveries"
	const events = "/repos/acme/widgets/issues/7/events"
	listComments := func(c *Client) error {
		_, err := c.ListIssueCommentsSince(ctx, "test-installation-token", "acme", "widgets", 7, now)
		return err
	}
	closeEvent := func(c *Client) error {
		_, _, err := c.NewestIssueCloseEventSince(ctx, "test-installation-token", "acme", "widgets", 7, now, func(IssueEvent) bool { return true })
		return err
	}
	for _, row := range []struct {
		name, path, refusal string
		first, second       []string
		body                string
		list                func(*Client) error
	}{
		{name: "a next page that is no number", path: comments, refusal: "the next page link names no page number",
			first: []string{`<{origin}` + comments + `?page=two>; rel="next"`}, body: `[{"id":1}]`, list: listComments},
		{name: "a next link with no page", path: comments, refusal: "the next page link names no page number",
			first: []string{`<{origin}` + comments + `?per_page=100>; rel="next"`}, body: `[{"id":1}]`, list: listComments},
		{name: "a next link with a cursor where the listing reads a page", path: comments, refusal: "the next page link names no page number",
			first: []string{`<{origin}` + comments + `?cursor=v1_7>; rel="next"`}, body: `[{"id":1}]`, list: listComments},
		{name: "a next link in a second Link header", path: comments, refusal: "the next page link names no page number",
			first: []string{`<{origin}` + comments + `?page=9>; rel="last"`, `<{origin}` + comments + `?page=2>; rel="next"`}, body: `[{"id":1}]`, list: listComments},
		{name: "a delivery next link with no cursor", path: deliveries, refusal: "the next page link names no cursor",
			first: []string{`<{origin}` + deliveries + `?page=2>; rel="next"`}, body: `[{"id":1}]`,
			list: func(c *Client) error {
				_, err := c.DeliveryPage(ctx, "")
				return err
			}},
		{name: "a last page that is no number", path: events, refusal: "the last page link names no page number",
			first: []string{`<{origin}` + events + `?page=last>; rel="last"`}, body: `[]`, list: closeEvent},
		{name: "a previous page that is no number", path: events, refusal: "the prev page link names no page number",
			first: []string{`<{origin}` + events + `?page=7>; rel="last"`}, second: []string{`<{origin}` + events + `?page=six>; rel="prev"`}, body: `[]`, list: closeEvent},
	} {
		t.Run(row.name, func(t *testing.T) {
			var calls atomic.Int32
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != row.path {
					githubtest.Unexpected(t, w, r)
					return
				}
				links := row.first
				switch calls.Add(1) {
				case 1:
				case 2:
					if row.second == nil {
						githubtest.Unexpected(t, w, r)
						return
					}
					links = row.second
				default:
					githubtest.Unexpected(t, w, r)
					return
				}
				for _, link := range links {
					w.Header().Add("Link", strings.ReplaceAll(link, "{origin}", githubtest.URL(r, "")))
				}
				_, _ = fmt.Fprint(w, row.body)
			}})
			err := row.list(pageTestClient(t, base))
			wantCalls := int32(1)
			if row.second != nil {
				wantCalls = 2
			}
			if got := calls.Load(); err == nil || !strings.Contains(err.Error(), row.refusal) || got != wantCalls {
				t.Fatalf("the listing ended with %v after %d requests; want an error naming %q after %d", err, got, row.refusal, wantCalls)
			}
		})
	}
}

func comparePage(t testing.TB, total, from, count, fill int) string {
	t.Helper()
	type entry struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	answer := struct {
		Status  string           `json:"status"`
		Total   int              `json:"total_commits"`
		Commits []entry          `json:"commits"`
		Files   []map[string]any `json:"files,omitempty"`
	}{Status: "ahead", Total: total, Commits: []entry{}}
	for n := from; n < from+count; n++ {
		commit := entry{SHA: fmt.Sprintf("%040d", n)}
		commit.Commit.Message = fmt.Sprintf("step %d", n)
		answer.Commits = append(answer.Commits, commit)
	}
	if fill > 0 {
		answer.Files = []map[string]any{{"filename": "big.txt", "patch": strings.Repeat("+", fill)}}
	}
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func comparePages(t testing.TB, total, size int) []string {
	t.Helper()
	var pages []string
	for from := 1; from <= total; from += size {
		pages = append(pages, comparePage(t, total, from, min(size, total-from+1), 0))
	}
	return pages
}

func wantWholeComparison(t *testing.T, commits []Commit, total int) {
	t.Helper()
	if len(commits) != total {
		t.Fatalf("the walk answered %d commits, want %d, whole", len(commits), total)
	}
	for i, commit := range commits {
		if want := fmt.Sprintf("%040d", i+1); commit.SHA != want || commit.Message != fmt.Sprintf("step %d", i+1) {
			t.Fatalf("commit %d = %+v, want %s, oldest first", i, commit, want)
		}
	}
}

// TestACompareListingIsWholeOrFails: CompareCommits answers the commits GitHub compares base and
// head over only whole, each page read under a token of its own. It fails a page whose total
// differs from page 1's, a total past maxCommits after page 1 alone (PageLimitError), a page 1 that
// holds no commit of a total above 0 before afterFirst runs (ErrCommitPageUndecodable), a walk whose
// pages end short of the total or list more, a page past its limit (*ResponseTooLargeError), a page
// that does not decode, and an error afterFirst answers. A GitHub that serves fewer commits a page
// than were asked still reads whole, and afterFirst is told the pages left sized from what page 1
// holds; the walk asks no page past those, and a page over 1 MiB within the limit reads.
func TestACompareListingIsWholeOrFails(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/compare/b0a5e...c0ffee"
	refused := errors.New("the walk may not go on")
	page := func(total, from, count, fill int) string { return comparePage(t, total, from, count, fill) }
	isUndecodable := func(err error) bool { return errors.Is(err, ErrCommitPageUndecodable) }
	naming := func(words string) func(error) bool {
		return func(err error) bool { return err != nil && strings.Contains(err.Error(), words) }
	}
	for _, row := range []struct {
		name       string
		pages      []string
		limit      int64
		afterFirst error
		commits    int
		failed     func(error) bool
		calls      int
		told       []int
	}{
		{name: "a short history", pages: comparePages(t, 3, 250), commits: 3, calls: 1, told: []int{3, 0}},
		{name: "a history of two pages", pages: comparePages(t, 300, 250), commits: 300, calls: 2, told: []int{300, 1}},
		{name: "a GitHub that serves 100 where 250 were asked", pages: comparePages(t, 6829, 100), commits: 6829, calls: 69, told: []int{6829, 68}},
		{name: "a page whose total differs from page 1's", pages: []string{page(4, 1, 2, 0), page(3, 3, 1, 0)},
			failed: naming("counts 3 commits on page 2, and counted 4 on page 1"), calls: 2, told: []int{4, 1}},
		{name: "a total past maxCommits", pages: []string{page(10_001, 1, 250, 0), page(10_001, 251, 250, 0)},
			failed: func(err error) bool { return errors.Is(err, PageLimitError(40)) }, calls: 1},
		{name: "a page 1 that holds no commit of a total above 0", pages: []string{page(3, 1, 0, 0), page(3, 1, 3, 0)},
			failed: isUndecodable, calls: 1},
		{name: "a later page that holds fewer commits than page 1, beside a page past those the total takes", pages: []string{page(4, 1, 2, 0), page(4, 3, 1, 0), page(4, 4, 1, 0)},
			failed: naming("ended with 3 of the 4 commits"), calls: 2, told: []int{4, 1}},
		{name: "a walk that ends short of its total", pages: []string{page(3, 1, 2, 0), page(3, 3, 0, 0)},
			failed: naming("ended with 2 of the 3 commits"), calls: 2, told: []int{3, 1}},
		{name: "a page that lists more commits than the total", pages: []string{page(2, 1, 3, 0)},
			failed: naming("lists 3 commits of the 2"), calls: 1, told: []int{2, 0}},
		{name: "a later page that lists more commits than the total", pages: []string{page(3, 1, 2, 0), page(3, 3, 2, 0)},
			failed: naming("lists 4 commits of the 3"), calls: 2, told: []int{3, 1}},
		{name: "an error afterFirst answers", pages: comparePages(t, 500, 250), afterFirst: refused,
			failed: func(err error) bool { return errors.Is(err, refused) }, calls: 1, told: []int{500, 1}},
		{name: "a page past its limit", pages: []string{page(3, 1, 3, 4096)}, limit: 1024,
			failed: func(err error) bool { var tooLarge *ResponseTooLargeError; return errors.As(err, &tooLarge) }, calls: 1},
		{name: "a page over 1 MiB under the 16 MiB limit", pages: []string{page(3, 1, 3, 1_200_000)}, commits: 3, calls: 1, told: []int{3, 0}},
		{name: "a later page that does not decode", pages: []string{page(4, 1, 2, 0), "{"}, failed: isUndecodable, calls: 2, told: []int{4, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				asked, err := strconv.Atoi(q.Get("page"))
				if r.URL.Path != path || err != nil || asked < 1 || asked > len(row.pages) || q.Get("per_page") != "250" {
					githubtest.Unexpected(t, w, r)
					return
				}
				calls.Add(1)
				_, _ = fmt.Fprint(w, row.pages[asked-1])
			}})
			var tokens atomic.Int32
			token := func(context.Context) (string, error) {
				return fmt.Sprintf("token-%d", tokens.Add(1)), nil
			}
			var told []int
			limit := cmp.Or(row.limit, 16<<20)
			list, err := pageTestClient(t, base).CompareCommits(t.Context(), "acme", "widgets", "b0a5e", "c0ffee", 250, 10_000, 4, limit, token, nil,
				func(total, pagesLeft int) error {
					told = []int{total, pagesLeft}
					return row.afterFirst
				})
			commits, read := list.Commits, list.Pages
			if row.failed == nil {
				if err != nil {
					t.Fatalf("the walk answered %d commits: %v; want %d, whole", len(commits), err, row.commits)
				}
				wantWholeComparison(t, commits, row.commits)
			} else if !row.failed(err) || commits != nil {
				t.Fatalf("the walk answered %d commits: %v; want no commits and the failure the row names", len(commits), err)
			}
			if got := int(calls.Load()); got != row.calls || read != row.calls || int(tokens.Load()) != row.calls {
				t.Errorf("the walk made %d calls, counted %d and asked %d tokens; want %d of each, one token a page", got, read, tokens.Load(), row.calls)
			}
			if !slices.Equal(told, row.told) {
				t.Errorf("afterFirst was told %v, want %v", told, row.told)
			}
		})
	}
}

// TestACompareListingAsksThePagesAfterPage1SideBySide: CompareCommits asks page 1 alone, and
// afterFirst runs before any other page is asked. Then it asks pages 2 to the last by number, width
// of them under way at once and never more, each under a token of its own, and lays out the
// commits in page order however GitHub's answers arrive: here the first width pages after page 1
// are held until all of them have arrived, and answered last first.
func TestACompareListingAsksThePagesAfterPage1SideBySide(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/compare/b0a5e...c0ffee"
	for _, row := range []struct {
		name               string
		total, size, width int
	}{
		{name: "one page at a time", total: 9, size: 2, width: 1},
		{name: "three pages at a time", total: 30, size: 3, width: 3},
		{name: "every page at once", total: 6829, size: 250, width: 32},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			served := comparePages(t, row.total, row.size)
			wave := min(row.width, len(served)-1)
			held := make(map[int]chan struct{}, wave)
			for page := 2; page <= wave+1; page++ {
				held[page] = make(chan struct{})
			}
			arrived, answered := make(chan int, wave), make(chan int, wave)
			var mu sync.Mutex
			var asked []int
			var underWay, most int
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				page, err := strconv.Atoi(q.Get("page"))
				if r.URL.Path != path || err != nil || page < 1 || page > len(served) || q.Get("per_page") != "250" {
					githubtest.Unexpected(t, w, r)
					return
				}
				mu.Lock()
				asked = append(asked, page)
				underWay++
				most = max(most, underWay)
				mu.Unlock()
				release, hold := held[page]
				if hold {
					arrived <- page
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				mu.Lock()
				underWay--
				mu.Unlock()
				_, _ = fmt.Fprint(w, served[page-1])
				if hold {
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Errorf("flush page %d: %v", page, err)
					}
					answered <- page
				}
			}})
			type walk struct {
				commits []Commit
				read    int
				err     error
			}
			walked := make(chan walk, 1)
			var tokens atomic.Int32
			var told []int
			go func() {
				list, err := pageTestClient(t, base).CompareCommits(t.Context(), "acme", "widgets", "b0a5e", "c0ffee", 250, 10_000, row.width, 16<<20,
					func(context.Context) (string, error) { return fmt.Sprintf("token-%d", tokens.Add(1)), nil }, nil,
					func(total, pagesLeft int) error {
						mu.Lock()
						defer mu.Unlock()
						told = []int{total, pagesLeft, len(asked)}
						return nil
					})
				walked <- walk{list.Commits, list.Pages, err}
			}()
			for range wave {
				testwait.Receive(t, "a page of the first width after page 1 to arrive", arrived)
			}
			for page := wave + 1; page >= 2; page-- {
				close(held[page])
				if got := testwait.Receive(t, "the page let go to be answered", answered); got != page {
					t.Fatalf("page %d was answered where page %d was let go", got, page)
				}
			}
			got := testwait.Receive(t, "the walk to end", walked)
			if got.err != nil {
				t.Fatalf("the walk answered %d commits: %v; want %d, whole", len(got.commits), got.err, row.total)
			}
			wantWholeComparison(t, got.commits, row.total)
			mu.Lock()
			defer mu.Unlock()
			if want := []int{row.total, len(served) - 1, 1}; !slices.Equal(told, want) {
				t.Errorf("afterFirst was told %v, the total, the pages left and the pages asked by then; want %v, with page 1 alone asked", told, want)
			}
			if asked[0] != 1 || !slices.Equal(slices.Sorted(slices.Values(asked)), pageNumbers(len(served))) {
				t.Errorf("the walk asked pages %v, want page 1 and then each of the %d pages once", asked, len(served))
			}
			if most < wave || most > row.width {
				t.Errorf("%d pages were under way at once, want %d: the width, or every page left where fewer", most, wave)
			}
			if got.read != len(served) || int(tokens.Load()) != len(served) {
				t.Errorf("the walk counted %d calls and asked %d tokens, want %d of each", got.read, tokens.Load(), len(served))
			}
		})
	}
}

func pageNumbers(count int) []int {
	numbers := make([]int, count)
	for i := range numbers {
		numbers[i] = i + 1
	}
	return numbers
}

// TestAComparePageThatFailsEndsTheWalk: a page after page 1 that GitHub refuses ends the walk with
// its error and no commit, without waiting for the pages under way beside it, whose requests it
// cuts, and asks no page after them.
func TestAComparePageThatFailsEndsTheWalk(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/compare/b0a5e...c0ffee"
	served := comparePages(t, 1000, 250)
	underWay, cut := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var asked []int
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		if r.URL.Path != path || err != nil || page < 1 || page > len(served) {
			githubtest.Unexpected(t, w, r)
			return
		}
		mu.Lock()
		asked = append(asked, page)
		mu.Unlock()
		switch page {
		case 2:
			close(underWay)
			<-r.Context().Done()
			close(cut)
		case 3:
			select {
			case <-underWay:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
		default:
			_, _ = fmt.Fprint(w, served[page-1])
		}
	}})
	type walk struct {
		commits []Commit
		read    int
		err     error
	}
	walked := make(chan walk, 1)
	go func() {
		list, err := pageTestClient(t, base).CompareCommits(t.Context(), "acme", "widgets", "b0a5e", "c0ffee", 250, 10_000, 2, 16<<20,
			func(context.Context) (string, error) { return "token", nil }, nil, nil)
		walked <- walk{list.Commits, list.Pages, err}
	}()
	got := testwait.Receive(t, "the walk to end at the refused page", walked)
	var refusal *StatusError
	if !errors.As(got.err, &refusal) || refusal.Status != http.StatusNotFound || !strings.Contains(got.err.Error(), "page 3") || got.commits != nil {
		t.Fatalf("the walk answered %d commits and %v, want no commit and page 3's 404", len(got.commits), got.err)
	}
	testwait.Receive(t, "page 2's request to be cut", cut)
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(asked)
	if !slices.Equal(asked, []int{1, 2, 3}) || got.read != 3 {
		t.Errorf("the walk asked pages %v and counted %d calls, want pages 1 to 3, and none after the refused page", asked, got.read)
	}
}

// TestAWidthUnder1ReadsEveryPageOneAtATime: readPagesSideBySide given a width under 1 still reads
// every page, first to last, one at a time. It runs in a synctest bubble: each read blocks on a
// gate, and the test counts the reads under way each time every goroutine of the walk is blocked
// (synctest.Wait) before it lets one read go on.
func TestAWidthUnder1ReadsEveryPageOneAtATime(t *testing.T) {
	t.Parallel()
	for _, width := range []int{0, -1} {
		t.Run(fmt.Sprintf("width %d", width), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				gate := make(chan struct{})
				done := make(chan error, 1)
				var mu sync.Mutex
				var read []int
				var underWay, most int
				go func() {
					done <- readPagesSideBySide(t.Context(), 2, 6, width, func(_ context.Context, page int) error {
						mu.Lock()
						read = append(read, page)
						underWay++
						mu.Unlock()
						<-gate
						mu.Lock()
						underWay--
						mu.Unlock()
						return nil
					})
				}()
				for {
					synctest.Wait()
					select {
					case err := <-done:
						if err != nil || !slices.Equal(read, []int{2, 3, 4, 5, 6}) || most != 1 {
							t.Fatalf("the walk read pages %v, %d under way at most, and answered %v; want pages 2 to 6 in order, one at a time, and no error", read, most, err)
						}
						return
					default:
					}
					mu.Lock()
					most = max(most, underWay)
					mu.Unlock()
					gate <- struct{}{}
				}
			})
		})
	}
}

// An Actions listing ends where the items it holds reach the total GitHub counts, or at an empty
// page, whatever page its Link names next: a Link that repeats or goes back would otherwise
// never end it. A listing read whole that ends short of that total fails.
func TestAnActionsListingEndsAtGitHubsCountOrAnEmptyPage(t *testing.T) {
	ctx := t.Context()
	const repoPath = "/repos/acme/widgets"
	const runPath = repoPath + "/actions/runs/7"
	now := time.Now().UTC().Truncate(time.Second)
	count := func(list func(ActionsPageDecode) error) (int, error) {
		var items int
		err := list(func(body []byte) (int, int, error) {
			var answer struct {
				Items []json.RawMessage `json:"items"`
				Total int               `json:"total_count"`
			}
			err := json.Unmarshal(body, &answer)
			items += len(answer.Items)
			return len(answer.Items), answer.Total, err
		})
		return items, err
	}
	for _, listing := range []struct {
		name, path string
		whole      bool
		list       func(*Client) (int, error)
	}{
		{"workflow runs", repoPath + "/actions/workflows/deploy.yml/runs", false, func(c *Client) (int, error) {
			return count(func(decode ActionsPageDecode) error {
				_, err := c.ListWorkflowRuns(ctx, "acme", "widgets", "deploy.yml", "", now, now, 0, -1, nil, nil, decode)
				return err
			})
		}},
		{"workflow runs at a head", repoPath + "/actions/workflows/ci.yaml/runs", true, func(c *Client) (int, error) {
			return count(func(decode ActionsPageDecode) error {
				return c.ListWorkflowRunsAtHead(ctx, "acme", "widgets", "ci.yaml", "merge_group", "c0ffee", nil, decode)
			})
		}},
		{"run jobs", runPath + "/jobs", false, func(c *Client) (int, error) {
			return count(func(decode ActionsPageDecode) error {
				return c.ListWorkflowRunJobs(ctx, "acme", "widgets", 7, 40, nil, decode)
			})
		}},
		{"attempt jobs", runPath + "/attempts/2/jobs", true, func(c *Client) (int, error) {
			return count(func(decode ActionsPageDecode) error {
				return c.ListWorkflowRunAttemptJobs(ctx, "acme", "widgets", 7, 2, 40, nil, decode)
			})
		}},
		{"run artifacts", runPath + "/artifacts", true, func(c *Client) (int, error) {
			return count(func(decode ActionsPageDecode) error {
				return c.ListWorkflowRunArtifacts(ctx, "acme", "widgets", 7, "", 100, nil, decode)
			})
		}},
	} {
		for _, end := range []struct {
			name                  string
			pages                 []string
			items                 int
			refusalOfWholeListing string
		}{
			{"a next link after the items GitHub counts", []string{`{"items":[1,2],"total_count":2}`}, 2, ""},
			{"an empty page that names a next page", []string{`{"items":[1],"total_count":3}`, `{"items":[],"total_count":3}`}, 1, "with 1 of the 3 items GitHub counts listed"},
			{"a total that changes between its pages", []string{`{"items":[1,2],"total_count":3}`, `{"items":[3],"total_count":2}`}, 3, "GitHub counts 2 items, and counted 3 on page 1"},
		} {
			t.Run(listing.name+"/"+end.name, func(t *testing.T) {
				var calls atomic.Int32
				base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case repoPath + "/installation":
						_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"actions":"read","metadata":"read"}}`)
					case "/app/installations/7/access_tokens":
						w.WriteHeader(http.StatusCreated)
						_, _ = fmt.Fprintf(w, `{"token":"test-installation-token","expires_at":%q}`, now.Add(time.Hour).Format(time.RFC3339))
					case listing.path:
						page := int(calls.Add(1))
						if page > len(end.pages) {
							githubtest.Unexpected(t, w, r)
							return
						}
						githubtest.LinkNextPage(w, r, page+1)
						_, _ = fmt.Fprint(w, end.pages[page-1])
					default:
						githubtest.Unexpected(t, w, r)
					}
				}})
				items, err := listing.list(pageTestClient(t, base))
				got := calls.Load()
				if listing.whole && end.refusalOfWholeListing != "" {
					if err == nil || !strings.Contains(err.Error(), end.refusalOfWholeListing) || got != int32(len(end.pages)) {
						t.Fatalf("the listing ended with %v after %d pages; want an error naming %q after %d", err, got, end.refusalOfWholeListing, len(end.pages))
					}
					return
				}
				if err != nil || items != end.items || got != int32(len(end.pages)) {
					t.Fatalf("the listing returned %d items after %d pages: %v; want %d items from %d pages", items, got, err, end.items, len(end.pages))
				}
			})
		}
	}
}

func pageTestClient(t *testing.T, base string, opts ...Option) *Client {
	t.Helper()
	_, key := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.page-test", PEM: key}, base, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return client
}
