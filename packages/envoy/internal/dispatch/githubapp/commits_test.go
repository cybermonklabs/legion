package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestHasCommitProvesAbsenceFromGitHubsNoCommitMessageAlone(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		header     map[string]string
		body       string
		held       bool
		unreadable bool
		limited    bool
		errorText  string
		errorEnd   string
	}{
		{
			name:   "the repository holds the commit",
			status: http.StatusOK,
			body:   mainCommit + "\n",
			held:   true,
		},
		{
			name:   "GitHub found no commit for the SHA",
			status: http.StatusUnprocessableEntity,
			body:   fmt.Sprintf(`{"message":"No commit found for SHA: %s","documentation_url":"https://docs.github.com/rest/commits/commits#get-a-commit"}`, mainCommit),
		},
		{
			name:      "another 422",
			status:    http.StatusUnprocessableEntity,
			body:      `{"message":"Validation failed, or the endpoint has been spammed."}`,
			errorText: "status 422",
		},
		{
			name:      "a 422 whose body is not JSON",
			status:    http.StatusUnprocessableEntity,
			body:      "No commit found for SHA: " + mainCommit,
			errorText: "status 422",
		},
		{
			name:       "the token is refused the resource",
			status:     http.StatusForbidden,
			body:       `{"message":"Resource not accessible by integration"}`,
			unreadable: true,
		},
		{
			name:    "the installation's rate limit is exhausted",
			status:  http.StatusForbidden,
			header:  map[string]string{"X-RateLimit-Remaining": "0", "Retry-After": "60"},
			body:    `{"message":"API rate limit exceeded for installation ID 77."}`,
			limited: true,
		},
		{
			name:       "the App cannot see the repository",
			status:     http.StatusNotFound,
			body:       `{"message":"Not Found"}`,
			unreadable: true,
		},
		{
			name:      "GitHub failed",
			status:    http.StatusInternalServerError,
			body:      `{"message":"Server Error"}`,
			errorText: "status 500",
		},
		{
			name:      "GitHub failed with no body",
			status:    http.StatusInternalServerError,
			errorText: "status 500",
			errorEnd:  "/repos/legion/arch/commits/" + mainCommit + ": status 500",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, r.Method+" "+r.URL.EscapedPath()+" "+r.Header.Get("Authorization")+" "+r.Header.Get("Accept"))
				for name, value := range tc.header {
					w.Header().Set(name, value)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})

			held, err := client.HasCommit(context.Background(), "ghs_installation", "legion", "arch", mainCommit)
			if held != tc.held {
				t.Fatalf("HasCommit on a %d = %v, %v; want %v", tc.status, held, err, tc.held)
			}
			limited, isLimit := AsRateLimit(err)
			switch {
			case tc.limited:
				if !isLimit || limited.Wait <= 0 {
					t.Fatalf("HasCommit on a rate-limited %d: err=%v, want the rate limit with a wait", tc.status, err)
				}
			case tc.unreadable:
				if !errors.Is(err, ErrRepositoryUnreadable) || !strings.Contains(err.Error(), "legion/arch") {
					t.Fatalf("HasCommit on a %d: err=%v, want ErrRepositoryUnreadable naming legion/arch", tc.status, err)
				}
			case tc.errorText != "":
				if err == nil || errors.Is(err, ErrRepositoryUnreadable) || isLimit {
					t.Fatalf("HasCommit on a %d: err=%v, want a failed read, neither unreadable nor a rate limit", tc.status, err)
				}
				if !strings.Contains(err.Error(), tc.errorText) || !strings.Contains(err.Error(), "/repos/legion/arch/commits/"+mainCommit) {
					t.Fatalf("HasCommit on a %d: err=%v, want %q and the target named", tc.status, err, tc.errorText)
				}
				if !strings.HasSuffix(err.Error(), tc.errorEnd) {
					t.Fatalf("HasCommit on a %d: err=%v, want it to end with %q", tc.status, err, tc.errorEnd)
				}
			default:
				if err != nil {
					t.Fatalf("HasCommit on a %d: err=%v, want none", tc.status, err)
				}
			}
			want := []string{"GET /repos/legion/arch/commits/" + mainCommit + " Bearer ghs_installation application/vnd.github.sha"}
			if !reflect.DeepEqual(asked, want) {
				t.Fatalf("GitHub saw %q, want %q", asked, want)
			}
		})
	}

	var none *Client
	if held, err := none.HasCommit(context.Background(), "ghs_installation", "legion", "arch", mainCommit); held || !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("HasCommit without a client = %v, %v; want false and ErrNoAppKey", held, err)
	}
}

func TestCommitOnBranchReadsAComparisonWhoseFirstPagePassesTheLimit(t *testing.T) {
	const baseCommit = "1111111111111111111111111111111111111111"
	file := `{"patch":"` + strings.Repeat("x", 4096) + `"},`
	files := strings.TrimSuffix(strings.Repeat(file, 300), ",")
	if len(files) <= responseLimit {
		t.Fatalf("the first page's files are %d bytes, want more than the client's limit of %d", len(files), responseLimit)
	}

	for _, base := range []struct {
		name string
		ref  string
	}{
		{"CommitBase", baseCommit},
		{"BranchBaseMain", "main"},
	} {
		for _, tc := range []struct {
			name   string
			status string
			held   bool
		}{
			{"AheadIsNotHeld", "ahead", false},
			{"IdenticalIsHeld", "identical", true},
			{"BehindIsHeld", "behind", true},
		} {
			t.Run(base.name+"/"+tc.name, func(t *testing.T) {
				var mu sync.Mutex
				var asked []string
				client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					asked = append(asked, r.Method+" "+r.URL.RequestURI())
					mu.Unlock()

					if r.URL.Query().Get("page") == "2" {
						fmt.Fprintf(w, `{"status":%q}`, tc.status)
					} else {
						fmt.Fprintf(w, `{"status":%q,"files":[%s]}`, tc.status, files)
					}
				})

				held, err := client.CommitOnBranch(t.Context(), "ghs_installation", "legion", "arch", base.ref, mainCommit)
				if err != nil || held != tc.held {
					t.Errorf("CommitOnBranch = %v, %v; want %v, nil", held, err, tc.held)
				}
				want := []string{"GET /repos/legion/arch/compare/" + base.ref + "..." + mainCommit + "?per_page=1&page=2"}
				mu.Lock()
				defer mu.Unlock()
				if !slices.Equal(asked, want) {
					t.Errorf("GitHub saw %q; want %q", asked, want)
				}
			})
		}
	}
}

// signedCommitText is the size of the signed text GitHub gave on 2027-01-02 for
// theorem-labs/agent-infra's 22bfed927f, the squash of the stacked pull request #28277: the
// verification.payload of its commit object, which holds the commit's whole text, where
// commit.message stops at about 64 KiB.
const signedCommitText = 1_724_755

// withSignedText is answer, one of GitHub's compare answers in githubtest's testdata, with size
// more bytes of message in the signed text (verification.payload) of the first commit object in the
// answer's member key: a commit with a long message, as GitHub sends it, with its fields in
// GitHub's order.
func withSignedText(t *testing.T, answer []byte, key string, size int) []byte {
	t.Helper()
	object := regexp.MustCompile(`"` + regexp.QuoteMeta(key) + `":\s*[{\[]`).FindIndex(answer)
	var payload []int
	if object != nil {
		payload = regexp.MustCompile(`"payload":\s*"`).FindIndex(answer[object[1]:])
	}
	if payload == nil {
		t.Fatalf("the answer has no signed commit text in %q", key)
	}
	cut := object[1] + payload[1]
	line := `* a squashed pull request's message line\n`
	return slices.Concat(answer[:cut], []byte(strings.Repeat(line, size/len(line)+1)), answer[cut:])
}

// GitHub sends each commit object that a compare answer names (base_commit, merge_base_commit and
// the one commit of page 2) whole, with its signed text, on every page, and before the status. So
// one commit with a long message puts each compare that names it past the client's 1 MiB limit,
// however near the two commits are: on 2027-01-02 theorem-labs/agent-infra's compare
// 9ed3e15d...22bfed92, page 2 of one commit, answered 1,803,730 bytes, behind by one, of which
// 1,724,755 were the signed text of the merge base 22bfed92. The compare reads keep only the status
// and the merge base, so each one answers there as it answers any other answer.
//
// Fails where a compare read holds GitHub's whole answer within the 1 MiB limit: each read answers
// a *ResponseTooLargeError.
func TestTheCompareReadsAnswerPastACommitWithALongSignedText(t *testing.T) {
	for _, tc := range []struct {
		fixture, key, status string
		held                 bool
	}{
		{"compare-behind.json", "merge_base_commit", "behind", true},
		{"compare-identical.json", "base_commit", "identical", true},
		{"compare-ahead.json", "commits", "ahead", false},
		{"compare-diverged.json", "base_commit", "diverged", false},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			answer := withSignedText(t, githubtest.ReadFixture(t, tc.fixture), tc.key, signedCommitText)
			var captured struct {
				URL       string `json:"url"`
				Status    string `json:"status"`
				MergeBase struct {
					SHA string `json:"sha"`
				} `json:"merge_base_commit"`
			}
			if err := json.Unmarshal(answer, &captured); err != nil || captured.Status != tc.status || len(answer) <= responseLimit {
				t.Fatalf("control: the answer is %d bytes with status %q (%v); want GitHub's %q answer past the %d-byte limit",
					len(answer), captured.Status, err, tc.status, responseLimit)
			}
			base, head, _ := strings.Cut(captured.URL[strings.LastIndex(captured.URL, "/")+1:], "...")
			client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(answer) })
			if held, err := client.CommitOnBranch(t.Context(), "ghs_installation", "cybermonklabs", "legion", base, head); err != nil || held != tc.held {
				t.Errorf("CommitOnBranch = %t, %v; want %t", held, err, tc.held)
			}
			if status, err := client.BranchComparison(t.Context(), "ghs_installation", "cybermonklabs", "legion", base, head); err != nil || status != tc.status {
				t.Errorf("BranchComparison = %q, %v; want %q", status, err, tc.status)
			}
			for _, exact := range []bool{false, true} {
				if got, err := client.mergeBase(t.Context(), "ghs_installation", "cybermonklabs", "legion", base, head, exact); err != nil || got != captured.MergeBase.SHA {
					t.Errorf("mergeBase (exact %t) = %q, %v; want %q", exact, got, err, captured.MergeBase.SHA)
				}
			}
		})
	}
}

func TestCommitOnBranchTellsTheComparesNotFoundFromARefusal(t *testing.T) {
	notAvailable := githubtest.ReadFixture(t, "compare-not-available.json")
	for _, tc := range []struct {
		name                 string
		status               int
		header               http.Header
		body                 string
		notFound, unreadable bool
		answered             bool
	}{
		{name: "NotFound", status: http.StatusNotFound, body: `{"message":"Not Found"}`, notFound: true, unreadable: true},
		{name: "Forbidden", status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`, unreadable: true},
		{name: "RateLimited", status: http.StatusForbidden, header: http.Header{"X-Ratelimit-Remaining": {"0"}}, body: `{"message":"API rate limit exceeded"}`},
		{name: "NoCommitFound", status: http.StatusUnprocessableEntity, body: `{"message":"No commit found for SHA: ` + mainCommit + `"}`, notFound: true},
		{name: "NotAvailable", status: http.StatusUnprocessableEntity, body: string(notAvailable), answered: true},
		{name: "UnrelatedHistories", status: http.StatusNotFound, body: `{"message":"No common ancestor between main and ` + mainCommit + `."}`, answered: true},
		{name: "Unprocessable", status: http.StatusUnprocessableEntity, body: `{"message":"Validation Failed"}`},
		{name: "Spammed", status: http.StatusUnprocessableEntity, body: `{"message":"Validation failed, or the endpoint has been spammed."}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				for name, values := range tc.header {
					w.Header()[name] = values
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			})
			held, err := client.CommitOnBranch(t.Context(), "ghs_installation", "legion", "arch", "main", mainCommit)
			if tc.answered {
				if held || err != nil {
					t.Fatalf("CommitOnBranch answered %d = %v, %v; want false and no error: GitHub answers this only where the branch does not hold the commit", tc.status, held, err)
				}
				return
			}
			if held || err == nil {
				t.Fatalf("CommitOnBranch answered %d = %v, %v; want false and an error", tc.status, held, err)
			}
			if got := errors.Is(err, ErrCompareNotFound); got != tc.notFound {
				t.Errorf("CommitOnBranch answered %d: errors.Is(%v, ErrCompareNotFound) = %v, want %v", tc.status, err, got, tc.notFound)
			}
			if got := errors.Is(err, ErrRepositoryUnreadable); got != tc.unreadable {
				t.Errorf("CommitOnBranch answered %d: errors.Is(%v, ErrRepositoryUnreadable) = %v, want %v", tc.status, err, got, tc.unreadable)
			}
			var limited *RateLimitError
			if got := errors.As(err, &limited); got != (tc.name == "RateLimited") {
				t.Errorf("CommitOnBranch answered %d: a rate limit = %v (%v)", tc.status, got, err)
			}
			var status *StatusError
			if got := errors.As(err, &status) && status.Status == http.StatusUnprocessableEntity; got != (tc.status == http.StatusUnprocessableEntity) {
				t.Errorf("CommitOnBranch answered %d: a StatusError 422 = %v (%v)", tc.status, got, err)
			}
		})
	}
}

func TestTheCompareReadNeverAsksForPageOne(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		held    bool
	}{
		{"compare-behind.json", true},
		{"compare-identical.json", true},
		{"compare-ahead.json", false},
		{"compare-diverged.json", false},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			answer := githubtest.ReadFixture(t, tc.fixture)
			var captured struct {
				URL        string `json:"url"`
				Status     string `json:"status"`
				BaseCommit struct {
					SHA string `json:"sha"`
				} `json:"base_commit"`
			}
			if err := json.Unmarshal(answer, &captured); err != nil {
				t.Fatal(err)
			}
			base, head, found := strings.Cut(captured.URL[strings.LastIndex(captured.URL, "/")+1:], "...")
			if !found || base != captured.BaseCommit.SHA {
				t.Fatalf("the fixture compares %q, want base...head", captured.URL)
			}
			var mu sync.Mutex
			var asked []url.Values
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked = append(asked, r.URL.Query())
				mu.Unlock()
				_, _ = w.Write(answer)
			})
			held, err := client.CommitOnBranch(t.Context(), "ghs_installation", "cybermonklabs", "legion", base, head)
			if err != nil || held != tc.held {
				t.Fatalf("CommitOnBranch over %s (status %s) = %v, %v; want %v", tc.fixture, captured.Status, held, err, tc.held)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(asked) != 1 || asked[0].Get("page") != "2" || asked[0].Get("per_page") != "1" {
				t.Fatalf("GitHub was asked %v, want one request for page 2 of one commit", asked)
			}
		})
	}
}

// BranchComparison answers GitHub's own status of the compare, and "diverged" for the two failures that
// CommitOnBranch reads as a branch that does not hold the commit: a merge window tells a base that
// GitHub has not moved yet, "ahead", from one rewritten under it.
func TestBranchComparisonNamesGitHubsStatus(t *testing.T) {
	notAvailable := githubtest.ReadFixture(t, "compare-not-available.json")
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{name: "Behind", status: http.StatusOK, body: `{"status":"behind"}`, want: "behind"},
		{name: "Identical", status: http.StatusOK, body: `{"status":"identical"}`, want: "identical"},
		{name: "Ahead", status: http.StatusOK, body: `{"status":"ahead"}`, want: "ahead"},
		{name: "Diverged", status: http.StatusOK, body: `{"status":"diverged"}`, want: "diverged"},
		{name: "NotAvailable", status: http.StatusUnprocessableEntity, body: string(notAvailable), want: "diverged"},
		{name: "UnrelatedHistories", status: http.StatusNotFound, body: `{"message":"No common ancestor between main and ` + mainCommit + `."}`, want: "diverged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			})
			got, err := client.BranchComparison(t.Context(), "ghs_installation", "legion", "arch", "main", mainCommit)
			if err != nil || got != tc.want {
				t.Errorf("BranchComparison over a %d answer %s = %q, %v; want %q", tc.status, tc.body, got, err, tc.want)
			}
		})
	}
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	if got, err := client.BranchComparison(t.Context(), "ghs_installation", "legion", "arch", "main", mainCommit); got != "" || !errors.Is(err, ErrCompareNotFound) {
		t.Errorf("BranchComparison over a 404 = %q, %v; want no status and ErrCompareNotFound", got, err)
	}
}

func TestJoinedComponentPreserved(t *testing.T) {
	const (
		mergeBase = 1 + iota
		protected
		reviewed
		join
		baseRoot
		reviewedRoot
		joinRoot
		baseDocs
		reviewedDocs
		joinDocs
		unchangedTree
		reviewedReplacement
		joinReplacement
		baseRemoved
		joinRemoved
		oldBlob
		newBlob
		unrelatedBlob
		oldGitlink
		newGitlink
	)
	const repoPath = "/repos/legion/arch"
	sha := func(id int) string { return fmt.Sprintf("%040x", id) }
	comparePath := func(left, right int) string {
		return repoPath + "/compare/" + sha(left) + "..." + sha(right) + "?per_page=1&page=2"
	}
	compare := func(status string, ancestor int) string {
		return fmt.Sprintf(`{"status":%q,"merge_base_commit":{"sha":%q}}`, status, sha(ancestor))
	}
	commitPath := func(id int) string { return repoPath + "/git/commits/" + sha(id) }
	commit := func(id, root int, parents ...int) string {
		parentObjects := make([]string, 0, len(parents))
		for _, parent := range parents {
			parentObjects = append(parentObjects, fmt.Sprintf(`{"sha":%q}`, sha(parent)))
		}
		return fmt.Sprintf(`{"sha":%q,"tree":{"sha":%q},"parents":[%s]}`, sha(id), sha(root), strings.Join(parentObjects, ","))
	}
	treePath := func(id int) string { return repoPath + "/git/trees/" + sha(id) }
	tree := func(id int, entries ...string) string {
		return fmt.Sprintf(`{"sha":%q,"tree":[%s],"truncated":false}`, sha(id), strings.Join(entries, ","))
	}
	entry := func(path, mode, kind string, id int) string {
		return fmt.Sprintf(`{"path":%q,"mode":%q,"type":%q,"sha":%q}`, path, mode, kind, sha(id))
	}
	dir := func(path string, id int) string { return entry(path, "040000", "tree", id) }
	blob := func(path string, id int) string { return entry(path, "100644", "blob", id) }
	docs := func(body, script, module string, extra ...string) string {
		return tree(joinDocs, append([]string{body, script, module, blob("independent", unrelatedBlob)}, extra...)...)
	}

	reviewedBody := blob("body.md", newBlob)
	reviewedScript := entry("script", "100755", "blob", oldBlob)
	reviewedModule := entry("module", "160000", "commit", newGitlink)
	joinedDocs := docs(reviewedBody, reviewedScript, reviewedModule)
	joinTree := func(replacement, nowFile string) string {
		return tree(joinRoot, dir("docs", joinDocs), dir("stable", unchangedTree), replacement,
			dir("removed", joinRemoved), nowFile, blob("joined-only", unrelatedBlob))
	}
	joinedReplacement := dir("replacement", joinReplacement)
	reviewedFile := blob("now-file", newBlob)
	ancestryPath := comparePath(join, reviewed)
	scopePath := comparePath(protected, reviewed)
	responses := map[string]string{
		ancestryPath:          compare("behind", reviewed),
		scopePath:             compare("diverged", mergeBase),
		commitPath(mergeBase): commit(mergeBase, baseRoot),
		commitPath(reviewed):  commit(reviewed, reviewedRoot, mergeBase),
		commitPath(join):      commit(join, joinRoot, protected, reviewed),
		treePath(baseRoot): tree(baseRoot,
			dir("docs", baseDocs), dir("stable", unchangedTree), blob("replacement", oldBlob),
			dir("removed", baseRemoved), dir("now-file", baseRemoved)),
		treePath(reviewedRoot): tree(reviewedRoot,
			dir("docs", reviewedDocs), dir("stable", unchangedTree), dir("replacement", reviewedReplacement),
			blob("now-file", newBlob)),
		treePath(joinRoot): joinTree(joinedReplacement, reviewedFile),
		treePath(baseDocs): tree(baseDocs,
			blob("body.md", oldBlob), blob("script", oldBlob), entry("module", "160000", "commit", oldGitlink),
			blob("retired", oldBlob)),
		treePath(reviewedDocs):        tree(reviewedDocs, reviewedBody, reviewedScript, reviewedModule),
		treePath(joinDocs):            joinedDocs,
		treePath(reviewedReplacement): tree(reviewedReplacement, blob("added", newBlob)),
		treePath(joinReplacement):     tree(joinReplacement, blob("added", newBlob), blob("independent", unrelatedBlob)),
		treePath(baseRemoved):         tree(baseRemoved, blob("deleted", oldBlob)),
		treePath(joinRemoved):         tree(joinRemoved, blob("independent", unrelatedBlob)),
	}

	for _, tc := range []struct {
		name, route, body string
		status            int
		compareOnly       bool
		want              bool
		wantError         bool
		wantCause         error
	}{
		{name: "contained and preserved", want: true},
		{name: "contained with a file changed", route: treePath(joinDocs), body: docs(blob("body.md", unrelatedBlob), reviewedScript, reviewedModule)},
		{name: "contained with a file reverted", route: treePath(joinDocs), body: docs(blob("body.md", oldBlob), reviewedScript, reviewedModule)},
		{name: "contained with a mode reverted", route: treePath(joinDocs), body: docs(reviewedBody, blob("script", oldBlob), reviewedModule)},
		{name: "contained with a gitlink reverted", route: treePath(joinDocs), body: docs(reviewedBody, reviewedScript, entry("module", "160000", "commit", oldGitlink))},
		{name: "contained with a replaced tree restored", route: treePath(joinRoot), body: joinTree(joinedReplacement, dir("now-file", baseRemoved))},
		{name: "contained with a replaced file restored", route: treePath(joinRoot), body: joinTree(blob("replacement", oldBlob), reviewedFile)},
		{name: "contained with a type change", route: treePath(joinDocs), body: docs(reviewedBody, entry("script", "120000", "blob", oldBlob), reviewedModule)},
		{name: "contained with a deleted file restored", route: treePath(joinDocs), body: docs(reviewedBody, reviewedScript, reviewedModule, blob("retired", oldBlob))},
		{name: "contained with an added file dropped", route: treePath(joinReplacement), body: tree(joinReplacement, blob("independent", unrelatedBlob))},
		{name: "contained with a deleted directory entry restored", route: treePath(joinRemoved), body: tree(joinRemoved, blob("deleted", oldBlob))},
		{name: "missing ancestry", route: ancestryPath, body: compare("diverged", mergeBase), compareOnly: true},
		{name: "ancestry response lacks a merge base", route: ancestryPath, body: `{"status":"behind"}`, compareOnly: true, wantError: true},
		{name: "ancestry response disagrees with the status", route: ancestryPath, body: compare("behind", mergeBase), compareOnly: true, wantError: true},
		{name: "scope response lacks a merge base", route: scopePath, body: `{"status":"diverged"}`, compareOnly: true, wantError: true},
		{name: "scope response disagrees with the status", route: scopePath, body: compare("behind", mergeBase), compareOnly: true, wantError: true},
		{name: "reviewed commit already on protected branch", route: scopePath, body: compare("behind", reviewed), compareOnly: true},
		{name: "a commit has a zero root tree", route: commitPath(join), body: commit(join, 0, protected, reviewed), wantError: true},
		{name: "a tree is truncated", route: treePath(joinDocs), body: strings.Replace(joinedDocs, `"truncated":false`, `"truncated":true`, 1), wantError: true, wantCause: ErrTreeTruncated},
		{name: "a tree has no completeness flag", route: treePath(joinDocs), body: strings.TrimSuffix(joinedDocs, `,"truncated":false}`) + "}", wantError: true},
		{name: "a tree has no entries field", route: treePath(joinRemoved), body: fmt.Sprintf(`{"sha":%q,"truncated":false}`, sha(joinRemoved)), wantError: true},
		{name: "a tree answers another object", route: treePath(joinDocs), body: tree(reviewedDocs, reviewedBody, reviewedScript, reviewedModule), wantError: true},
		{name: "a tree answers an unknown entry mode", route: treePath(joinDocs), body: docs(reviewedBody, entry("script", "100700", "blob", oldBlob), reviewedModule), wantError: true},
		{name: "a nonrecursive tree answers a nested path", route: treePath(joinDocs), body: docs(blob("nested/body.md", newBlob), reviewedScript, reviewedModule), wantError: true},
		{name: "a tree is unreadable", route: treePath(joinDocs), status: http.StatusNotFound, body: `{"message":"Not Found"}`, wantError: true, wantCause: ErrRepositoryUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				target := r.URL.RequestURI()
				body, known := responses[target]
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer ghs_installation" ||
					!known || tc.compareOnly && target != ancestryPath && target != tc.route {
					t.Errorf("unexpected GitHub request: %s %s, authorization %q", r.Method, target, r.Header.Get("Authorization"))
					http.NotFound(w, r)
					return
				}
				if target == tc.route {
					body = tc.body
					if tc.status != 0 {
						w.WriteHeader(tc.status)
					}
				}
				fmt.Fprint(w, body)
			})
			got, err := client.JoinedComponentPreserved(t.Context(), "ghs_installation", "legion", "arch", sha(protected), sha(reviewed), sha(join))
			if got != tc.want || (err != nil) != tc.wantError {
				t.Fatalf("JoinedComponentPreserved = %v, %v, want %v (error: %v)", got, err, tc.want, tc.wantError)
			}
			if tc.wantCause != nil && !errors.Is(err, tc.wantCause) {
				t.Fatalf("JoinedComponentPreserved error = %v, want %v", err, tc.wantCause)
			}
		})
	}
}

func TestCommitOnBranchLeavesAnUnknownComparisonUndecided(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{}`, `{"status":"unknown"}`} {
		client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) })
		if held, err := client.CommitOnBranch(t.Context(), "ghs_installation", "legion", "arch", "main", mainCommit); held || err == nil {
			t.Errorf("CommitOnBranch after GitHub answered %s = %t, %v, want no verdict and an error", body, held, err)
		}
	}
}
