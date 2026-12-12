//go:build intake_harness && unix

package harness

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	readersProject          = "HARNESS"
	readersDaemonUser       = "readers-daemon"
	readersDispatchAppID    = "900000099"
	readersDispatchClientID = "Iv23liReadersFixture01"
	readersDispatchAppSlug  = "readers-merge-window"
	readersInstallationID   = 701
	readersBaseSHA          = "1111111111111111111111111111111111111111"
	readersDaemonTestBinEnv = "ENVOY_READERS_DAEMON_TEST_BIN"
)

// ReadersHead identifies one recorded pull request head that both the full
// daemon and Dispatch's merge window watch.
type ReadersHead struct {
	Number int    `json:"number"`
	SHA    string `json:"sha"`
}

// ReadersDaemonCheckRun mirrors the daemon's recorded check_runs element.
type ReadersDaemonCheckRun struct {
	Name       string `json:"name"`
	ID         int64  `json:"id"`
	Head       string `json:"head,omitempty"`
	Conclusion string `json:"conclusion,omitempty"`
}

// ReadersDaemonSettlementStep captures one settlement recorded inside the
// daemon's pull_requests.head_run.steps in application order.
type ReadersDaemonSettlementStep struct {
	Head       string                  `json:"head"`
	Generation int64                   `json:"generation"`
	Snapshot   string                  `json:"snapshot"`
	CheckRuns  []ReadersDaemonCheckRun `json:"checkRuns"`
	Failing    []string                `json:"failing"`
	Cancelled  []string                `json:"cancelled"`
}

// ReadersDaemonState holds real SQL observations from the daemon's database.
type ReadersDaemonState struct {
	ProcessedEventCount int        `json:"processed_event_count"`
	ProcessedAt         *time.Time `json:"processed_at,omitempty"`
	Repo                string     `json:"repo"`
	Number              int        `json:"number"`
	// IssueGitHubRepo is the repository the daemon records for the pull request's issue: the
	// daemon applies a settlement only where it is the settlement's (workflow ownPullRequest).
	IssueGitHubRepo          string                        `json:"issue_github_repo"`
	HeadSHA                  string                        `json:"head_sha"`
	CheckedHead              string                        `json:"checked_head"`
	Generation               int64                         `json:"generation"`
	Snapshot                 string                        `json:"snapshot"`
	CheckRuns                []ReadersDaemonCheckRun       `json:"check_runs"`
	Failing                  []string                      `json:"failing"`
	Cancelled                []string                      `json:"cancelled"`
	HeadRunSteps             []ReadersDaemonSettlementStep `json:"head_run_steps"`
	HeadRunSettlementMatches int                           `json:"head_run_settlement_matches"`
	ConsumerPositionSeq      uint64                        `json:"consumer_position_seq"`
	ConsumerPositionTime     *time.Time                    `json:"consumer_position_time,omitempty"`
}

// ReadersWindowState holds real SQL observations from Dispatch's
// pull_request_window_checks table.
type ReadersWindowState struct {
	Present      bool                  `json:"present"`
	Repo         string                `json:"repo"`
	Number       int                   `json:"number"`
	HeadSHA      string                `json:"head_sha"`
	Generation   uint64                `json:"generation"`
	Snapshot     string                `json:"snapshot"`
	CheckRuns    []cistore.CheckRunRef `json:"check_runs"`
	FailedChecks []string              `json:"failed_checks"`
	Unread       bool                  `json:"unread"`
	UpdatedAt    *time.Time            `json:"updated_at,omitempty"`
	Settlement   cistore.Summary       `json:"settlement"`
}

// ReadersObservation is one serializable intermediate reading of a settlement
// across ENVOY_NOTIFICATIONS, the daemon database and Dispatch's merge window.
type ReadersObservation struct {
	ObservedAt    time.Time          `json:"observed_at"`
	Sequence      uint64             `json:"sequence"`
	Subject       string             `json:"subject"`
	EventID       string             `json:"event_id"`
	SourceEventID string             `json:"source_event_id"`
	DedupeKey     string             `json:"dedupe_key"`
	Repo          string             `json:"repo"`
	Number        int                `json:"number"`
	SHA           string             `json:"sha"`
	Generation    uint64             `json:"generation"`
	Snapshot      string             `json:"snapshot"`
	Daemon        ReadersDaemonState `json:"daemon"`
	Window        ReadersWindowState `json:"window"`
}

type readersReadyPayload struct {
	Database  string        `json:"database"`
	DaemonURL string        `json:"daemon_url"`
	Consumer  string        `json:"consumer"`
	Repo      string        `json:"repo"`
	Heads     []ReadersHead `json:"heads"`
	Startup   string        `json:"startup"`
	StandIns  []string      `json:"stand_ins"`
}

type readersFixtureRecord struct {
	mu       sync.Mutex
	requests []string
}

func (f *readersFixtureRecord) add(line string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, line)
}

func (f *readersFixtureRecord) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

var (
	readersFixturesMu sync.Mutex
	readersFixtures   = map[string]*readersFixtureRecord{}

	readersDaemonBuildOnce sync.Once
	readersDaemonBuildPath string
	readersDaemonBuildErr  error
)

// ReadersOptions configures Dispatch's real merge-window prerequisites and a
// daemon-granted NATS user on Options. Callers may set Dir or merge additional
// ExtraUsers/DispatchEnv before passing the returned Options to Start.
func ReadersOptions(t testing.TB, repo string, heads []ReadersHead) Options {
	t.Helper()
	owner, name := readersSplitRepo(t, repo)
	if len(heads) == 0 {
		t.Fatal("ReadersOptions requires at least one head")
	}
	for _, head := range heads {
		if head.Number <= 0 || len(head.SHA) != 40 {
			t.Fatalf("ReadersOptions invalid head %+v", head)
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate throwaway merge-window App key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	pemB64 := base64.StdEncoding.EncodeToString(pemBytes)

	rec := &readersFixtureRecord{}
	server := readersStartGitHubAndWorkerFixture(t, owner, name, heads, rec)
	readersFixturesMu.Lock()
	readersFixtures[server.URL] = rec
	readersFixturesMu.Unlock()
	t.Cleanup(func() {
		readersFixturesMu.Lock()
		delete(readersFixtures, server.URL)
		readersFixturesMu.Unlock()
	})

	return Options{
		Dispatch: true,
		DispatchEnv: map[string]string{
			"DISPATCH_GITHUB_API_BASE":         server.URL,
			"DISPATCH_APP_CLIENT_ID":           readersDispatchClientID,
			"DISPATCH_APP_ID":                  readersDispatchAppID,
			"DISPATCH_APP_SLUG":                readersDispatchAppSlug,
			"DISPATCH_APP_PEM_B64":             pemB64,
			"DISPATCH_MERGE_WINDOW_REPOS":      repo,
			"DISPATCH_MERGE_WINDOW_WORKER_URL": server.URL,
		},
		ExtraUsers: map[string]natsgrant.Permissions{
			readersDaemonUser: natsgrant.Daemon(),
		},
	}
}

func readersSplitRepo(t testing.TB, repo string) (string, string) {
	t.Helper()
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") {
		t.Fatalf("invalid repository %q: want owner/name", repo)
	}
	return owner, name
}

func readersStartGitHubAndWorkerFixture(t testing.TB, owner, name string, heads []ReadersHead, rec *readersFixtureRecord) *httptest.Server {
	t.Helper()
	repo := owner + "/" + name
	byNumber := make(map[int]ReadersHead, len(heads))
	for _, h := range heads {
		byNumber[h.Number] = h
	}
	createdAt := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	approvedAt := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Second)
	installPerms := map[string]string{
		"actions":       "read",
		"checks":        "write",
		"contents":      "read",
		"issues":        "read",
		"metadata":      "read",
		"pull_requests": "read",
		"statuses":      "read",
	}
	graphqlPull := func(h ReadersHead) map[string]any {
		reviewID := int64(5000 + h.Number)
		opinion := map[string]any{
			"databaseId":  reviewID,
			"state":       "APPROVED",
			"submittedAt": approvedAt.Format(time.RFC3339),
			"author":      map[string]any{"login": "readers-approver"},
			"commit":      map[string]any{"oid": h.SHA},
		}
		history := map[string]any{
			"databaseId":                reviewID,
			"state":                     "APPROVED",
			"submittedAt":               approvedAt.Format(time.RFC3339),
			"authorCanPushToRepository": true,
			"author":                    map[string]any{"login": "readers-approver"},
			"commit":                    map[string]any{"oid": h.SHA},
		}
		return map[string]any{
			"number":            h.Number,
			"state":             "OPEN",
			"updatedAt":         approvedAt.Format(time.RFC3339),
			"headRefOid":        h.SHA,
			"headRefName":       fmt.Sprintf("native-readers-%d", h.Number),
			"baseRefName":       "main",
			"isCrossRepository": false,
			"isDraft":           false,
			"mergeable":         "MERGEABLE",
			"stack":             nil,
			"latestOpinionatedReviews": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
				"nodes":    []any{opinion},
			},
			"reviews": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
				"nodes":    []any{history},
			},
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/repos/"+repo+"/installation" || r.URL.Path == fmt.Sprintf("/app/installations/%d", readersInstallationID)):
			rec.add(r.Method + " " + r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          readersInstallationID,
				"app_slug":    readersDispatchAppSlug,
				"permissions": installPerms,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			rec.add(r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery)
			if r.URL.Query().Get("page") == "" || r.URL.Query().Get("page") == "1" {
				_ = json.NewEncoder(w).Encode([]map[string]any{{
					"id":          readersInstallationID,
					"app_slug":    readersDispatchAppSlug,
					"account":     map[string]string{"login": owner},
					"permissions": installPerms,
				}})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
			rec.add(r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery)
			if r.URL.Query().Get("page") == "" || r.URL.Query().Get("page") == "1" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"total_count":  1,
					"repositories": []map[string]any{{"id": 11, "name": name, "full_name": repo}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "repositories": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", readersInstallationID):
			rec.add(r.Method + " " + r.URL.Path)
			var asked struct {
				Permissions  map[string]string `json:"permissions"`
				Repositories []string          `json:"repositories"`
			}
			_ = json.NewDecoder(r.Body).Decode(&asked)
			if len(asked.Permissions) == 0 {
				asked.Permissions = installPerms
			}
			resp := map[string]any{
				"token":       "ghs_readers_fixture_701",
				"expires_at":  time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
				"permissions": asked.Permissions,
			}
			if len(asked.Repositories) > 0 {
				resp["repositories"] = []map[string]any{{"id": 11, "name": name, "full_name": repo}}
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo:
			rec.add(r.Method + " " + r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             11,
				"name":           name,
				"full_name":      repo,
				"default_branch": "main",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/rules/branches/main":
			rec.add(r.Method + " " + r.URL.Path)
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/"+repo+"/commits/") && strings.HasSuffix(r.URL.Path, "/check-runs"):
			rec.add(r.Method + " " + r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "check_runs": []any{}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/"+repo+"/pulls/"):
			rec.add(r.Method + " " + r.URL.Path)
			rest := strings.TrimPrefix(r.URL.Path, "/repos/"+repo+"/pulls/")
			numStr, suffix, hasSuffix := strings.Cut(rest, "/")
			num, err := strconv.Atoi(numStr)
			head, ok := byNumber[num]
			if err != nil || !ok {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			if !hasSuffix {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"number":     head.Number,
					"title":      fmt.Sprintf("Native readers PR #%d", head.Number),
					"html_url":   fmt.Sprintf("https://example.invalid/%s/pull/%d", repo, head.Number),
					"user":       map[string]string{"login": "readers-author"},
					"labels":     []any{},
					"body":       "",
					"state":      "open",
					"merged":     false,
					"created_at": createdAt.Format(time.RFC3339),
					"updated_at": approvedAt.Format(time.RFC3339),
					"head": map[string]any{
						"ref":  fmt.Sprintf("native-readers-%d", head.Number),
						"sha":  head.SHA,
						"repo": map[string]any{"full_name": repo},
					},
					"base": map[string]any{
						"ref":  "main",
						"repo": map[string]any{"archived": false},
					},
				})
				return
			}
			if suffix == "commits" {
				_ = json.NewEncoder(w).Encode([]map[string]any{{
					"sha": head.SHA,
					"commit": map[string]any{
						"author":    map[string]any{"date": createdAt.Format(time.RFC3339)},
						"committer": map[string]any{"date": createdAt.Format(time.RFC3339)},
						"message":   fmt.Sprintf("readers fixture commit %d", head.Number),
					},
				}})
				return
			}
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+repo+"/check-runs":
			rec.add(r.Method + " " + r.URL.Path)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9001})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/repos/"+repo+"/check-runs/"):
			rec.add(r.Method + " " + r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 9001})
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, `{"message":"bad graphql request"}`, http.StatusBadRequest)
				return
			}
			switch {
			case strings.Contains(req.Query, "mergeQueue"):
				rec.add("POST /graphql mergeQueue")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"repository": map[string]any{
							"nameWithOwner": repo,
							"defaultBranchRef": map[string]any{
								"name":   "main",
								"target": map[string]any{"oid": readersBaseSHA},
							},
							"mergeQueue": nil,
						},
						"rateLimit": map[string]any{"cost": 1},
					},
				})
			case strings.Contains(req.Query, "pullRequests(states:OPEN"):
				rec.add("POST /graphql pullRequests(OPEN)")
				nodes := make([]any, 0, len(heads))
				for _, h := range heads {
					nodes = append(nodes, graphqlPull(h))
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"repository": map[string]any{
							"nameWithOwner": repo,
							"pullRequests": map[string]any{
								"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
								"nodes":    nodes,
							},
						},
						"rateLimit": map[string]any{"cost": 1},
					},
				})
			case strings.Contains(req.Query, "pullRequest(number:"):
				repoObj := map[string]any{"nameWithOwner": repo}
				var askedNums []string
				for key, val := range req.Variables {
					if idx, ok := strings.CutPrefix(key, "n"); ok {
						num := int(0)
						if f, ok := val.(float64); ok {
							num = int(f)
						}
						askedNums = append(askedNums, strconv.Itoa(num))
						if h, exists := byNumber[num]; exists {
							repoObj["p"+idx] = graphqlPull(h)
						} else {
							repoObj["p"+idx] = nil
						}
					}
				}
				slices.Sort(askedNums)
				rec.add("POST /graphql pullRequest(direct:" + strings.Join(askedNums, ",") + ")")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"repository": repoObj,
						"rateLimit":  map[string]any{"cost": 1},
					},
				})
			default:
				rec.add("POST /graphql other")
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": 1}}})
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/conflicts":
			rec.add(r.Method + " " + r.URL.Path)
			var req struct {
				Questions []json.RawMessage `json:"questions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			answers := make([]map[string]any, len(req.Questions))
			for i := range answers {
				answers[i] = map[string]any{"conflict": false}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/forward-merges":
			rec.add(r.Method + " " + r.URL.Path)
			var req struct {
				Pairs []json.RawMessage `json:"pairs"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			answers := make([]map[string]any, len(req.Pairs))
			for i := range answers {
				answers[i] = map[string]any{"forward_merge": false}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		default:
			rec.add(r.Method + " " + r.URL.Path + " (404)")
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// Readers manages the real same-head daemon process alongside Dispatch's merge
// window on a launcher Stack, and exposes intermediate SQL observations and
// allowlisted sanitized artifact export.
type Readers struct {
	Stack        *Stack
	Repo         string
	Owner        string
	Name         string
	Heads        []ReadersHead
	Consumer     string
	BinaryPath   string
	BinarySHA256 string
	LogPath      string
	DaemonURL    string
	Database     string
	Argv         []string

	workDir      string
	exportDir    string
	cmd          *exec.Cmd
	done         chan struct{}
	waitErr      error
	daemonPool   *pgxpool.Pool
	dispatchPool *pgxpool.Pool
	secrets      []string
	readiness    map[string]any
	observations []ReadersObservation
	stopped      bool
	fixture      *readersFixtureRecord
}

// StartReaders compiles the tagged daemon helper binary (or uses
// ENVOY_READERS_DAEMON_TEST_BIN when set), boots the real daemon process with
// seeded repository/PR records, waits for DeliverNew readiness on both the
// daemon and Dispatch consumers plus Dispatch's initial merge-window reconcile
// pass, and connects observation pools to both databases.
func StartReaders(t testing.TB, stack *Stack, repo string, heads []ReadersHead) *Readers {
	t.Helper()
	if stack == nil || stack.Dispatch() == nil {
		t.Fatal("StartReaders requires a Stack started with Options.Dispatch=true")
	}
	if stack.SeedFiles[readersDaemonUser] == "" {
		t.Fatalf("StartReaders requires ExtraUsers[%q]=natsgrant.Daemon() from ReadersOptions", readersDaemonUser)
	}
	owner, name := readersSplitRepo(t, repo)
	if len(heads) == 0 {
		t.Fatal("StartReaders requires at least one head")
	}
	adminDSN := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if adminDSN == "" {
		adminDSN = os.Getenv("LEGION_TEST_PG_DSN")
	}
	if adminDSN == "" {
		t.Fatal("StartReaders requires DISPATCH_TEST_DATABASE_URL or LEGION_TEST_PG_DSN")
	}
	adminURL := plainPostgresURL(t, adminDSN)
	dispatchDSN := stack.Dispatch().Env["DATABASE_URL"]
	if dispatchDSN == "" {
		t.Fatal("Dispatch DATABASE_URL is empty")
	}
	dispatchToken := stack.Dispatch().Env["DISPATCH_AGENT_TOKEN"]
	if dispatchToken == "" {
		t.Fatal("Dispatch DISPATCH_AGENT_TOKEN is empty")
	}

	repoRoot := readersRepoRoot(t)
	binaryPath := readersDaemonBinary(t, repoRoot)
	binaryHash := readersHashFile(t, binaryPath)

	workDir := filepath.Join(stack.Dir, "readers-daemon")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(workDir, "dispatch-token")
	if err := os.WriteFile(tokenFile, []byte(dispatchToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	readyFile := filepath.Join(workDir, "ready.json")
	inputFile := filepath.Join(workDir, "input.json")
	inputPayload := map[string]any{
		"project":             readersProject,
		"repo":                repo,
		"nats_urls":           stack.URLs(),
		"nats_seed_file":      stack.SeedFiles[readersDaemonUser],
		"dispatch_url":        "http://" + stack.Dispatch().Address,
		"dispatch_token_file": tokenFile,
		"ready_file":          readyFile,
		"heads":               heads,
	}
	writeJSON(t, inputFile, inputPayload)

	logPath := filepath.Join(stack.Dir, "logs", "readers-daemon-1.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{
		"-test.v",
		"-test.count=1",
		"-test.timeout=0",
		"-test.run=^TestIntakeNativeReaderProcess$",
		"-intake-native-reader-input", inputFile,
	}
	cmd := exec.Command(binaryPath, argv...)
	cmd.Dir = filepath.Join(repoRoot, "packages", "daemon")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	helperHome := filepath.Join(workDir, "home")
	helperTmp := filepath.Join(workDir, "tmp")
	for _, sub := range []string{helperHome, helperTmp} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			_ = logFile.Close()
			t.Fatal(err)
		}
	}
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + helperHome,
		"XDG_CONFIG_HOME=" + helperHome,
		"XDG_DATA_HOME=" + helperHome,
		"TMPDIR=" + helperTmp,
		"LANG=C.UTF-8",
		"GOMAXPROCS=2",
		"GOGC=20",
		"LEGION_TEST_PG_DSN=" + adminURL,
	}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		t.Fatalf("start daemon reader helper: %v", err)
	}
	done := make(chan struct{})
	r := &Readers{
		Stack:        stack,
		Repo:         repo,
		Owner:        owner,
		Name:         name,
		Heads:        slices.Clone(heads),
		BinaryPath:   binaryPath,
		BinarySHA256: binaryHash,
		LogPath:      logPath,
		Argv:         append([]string{binaryPath}, argv...),
		workDir:      workDir,
		exportDir:    readersExportBase(stack.Dir),
		cmd:          cmd,
		done:         done,
		secrets:      []string{adminDSN, adminURL, dispatchDSN, dispatchToken},
	}
	if pem := stack.Dispatch().Env["DISPATCH_APP_PEM_B64"]; pem != "" {
		r.secrets = append(r.secrets, pem)
	}
	if apiBase := stack.Dispatch().Env["DISPATCH_GITHUB_API_BASE"]; apiBase != "" {
		readersFixturesMu.Lock()
		r.fixture = readersFixtures[apiBase]
		readersFixturesMu.Unlock()
	}
	// waitErr is written before done closes, so a reader after <-done sees the
	// helper's real exit: nil only for status 0.
	go func() {
		r.waitErr = cmd.Wait()
		_ = logFile.Close()
		close(done)
	}()
	// Stop daemon reader BEFORE stack.cleanup tears down Dispatch and NATS, and
	// close our own Postgres pools BEFORE asking the helper to drop its DB.
	t.Cleanup(func() { r.Stop(t) })

	// 1. Wait for daemon helper ready.json.
	var ready readersReadyPayload
	if !testwait.Holds(waitBound(t, 2*time.Minute), 100*time.Millisecond, func() bool {
		if !r.running() {
			return true
		}
		data, err := os.ReadFile(readyFile)
		if err != nil {
			return false
		}
		return json.Unmarshal(data, &ready) == nil && ready.Database != "" && ready.Consumer != ""
	}) || !r.running() || ready.Database == "" {
		t.Fatalf("daemon reader helper did not become ready:\n%s", r.LogTail(120))
	}
	r.Database = ready.Database
	r.DaemonURL = ready.DaemonURL
	r.Consumer = ready.Consumer

	// 2. Open bounded observation pools to both Postgres databases.
	daemonPoolCfg, err := pgxpool.ParseConfig(adminURL)
	if err != nil {
		t.Fatal("parse admin Postgres config for daemon observations")
	}
	daemonPoolCfg.ConnConfig.Database = r.Database
	daemonPoolCfg.MaxConns = 2
	r.daemonPool, err = pgxpool.NewWithConfig(context.Background(), daemonPoolCfg)
	if err != nil {
		t.Fatal("open daemon observation pool")
	}
	dispatchPoolCfg, err := pgxpool.ParseConfig(dispatchDSN)
	if err != nil {
		t.Fatal("parse Dispatch Postgres config for window observations")
	}
	dispatchPoolCfg.MaxConns = 2
	r.dispatchPool, err = pgxpool.NewWithConfig(context.Background(), dispatchPoolCfg)
	if err != nil {
		t.Fatal("open Dispatch observation pool")
	}

	// 3. Wait for DeliverNew readiness on both readers and initial WindowReconcile pass.
	_, js := stack.Provisioning(t)
	wantFilter := contracts.GithubRepositoryPrefix(owner, name) + ".>"
	var daemonInfo, dispatchInfo *nats.ConsumerInfo
	var daemonErr, dispatchErr error
	if !testwait.Holds(waitBound(t, 90*time.Second), 100*time.Millisecond, func() bool {
		if !r.running() {
			return true
		}
		daemonInfo, daemonErr = js.ConsumerInfo(bus.Stream, r.Consumer)
		if daemonErr != nil || daemonInfo == nil {
			return false
		}
		filters := daemonInfo.Config.FilterSubjects
		if daemonInfo.Config.FilterSubject != "" {
			filters = append(slices.Clone(filters), daemonInfo.Config.FilterSubject)
		}
		if !slices.Contains(filters, wantFilter) || daemonInfo.NumWaiting == 0 {
			return false
		}
		dispatchInfo, dispatchErr = js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if dispatchErr != nil || dispatchInfo == nil || !dispatchInfo.PushBound {
			return false
		}
		return true
	}) || !r.running() {
		t.Fatalf("readers DeliverNew readiness failed (daemon=%v err=%v dispatch=%v err=%v)\ndaemon:\n%s\ndispatch:\n%s",
			daemonInfo != nil, daemonErr, dispatchInfo != nil, dispatchErr, r.LogTail(80), stack.Dispatch().LogTail(80))
	}

	var windowRepoReady bool
	var windowFactsCount int
	if !testwait.Holds(waitBound(t, 90*time.Second), 150*time.Millisecond, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := r.dispatchPool.QueryRow(ctx, `select exists(select 1 from merge_window_repositories where repo = $1)`, repo).Scan(&windowRepoReady); err != nil || !windowRepoReady {
			return false
		}
		if err := r.dispatchPool.QueryRow(ctx, `select count(*) from pull_request_window_facts where repo = $1`, repo).Scan(&windowFactsCount); err != nil {
			return false
		}
		return windowFactsCount >= len(heads)
	}) {
		t.Fatalf("Dispatch WindowReconcile initial pass did not complete for %s (repo_ready=%t facts=%d/%d)\ndispatch:\n%s",
			repo, windowRepoReady, windowFactsCount, len(heads), stack.Dispatch().LogTail(100))
	}

	r.readiness = map[string]any{
		"repo":                      repo,
		"heads":                     heads,
		"daemon_consumer":           r.Consumer,
		"daemon_filter_subjects":    daemonInfo.Config.FilterSubjects,
		"daemon_num_waiting":        daemonInfo.NumWaiting,
		"daemon_deliver_policy":     daemonInfo.Config.DeliverPolicy,
		"dispatch_consumer":         bus.DispatchDeliveryDurable,
		"dispatch_push_bound":       dispatchInfo.PushBound,
		"dispatch_deliver_policy":   dispatchInfo.Config.DeliverPolicy,
		"window_repository_ready":   windowRepoReady,
		"window_facts_seeded_count": windowFactsCount,
		"daemon_startup":            ready.Startup,
		"daemon_stand_ins":          ready.StandIns,
	}
	return r
}

func (r *Readers) running() bool {
	if r.done == nil {
		return false
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// Stop closes observation pools, then terminates the daemon helper process by
// exact PID so it shuts down the daemon and drops its clone DB, and joins its
// exit. A helper that exits other than with status 0 fails the test with its
// wait error, one that had already exited before Stop included.
func (r *Readers) Stop(t testing.TB) {
	t.Helper()
	if r.stopped {
		return
	}
	r.stopped = true
	if r.daemonPool != nil {
		r.daemonPool.Close()
		r.daemonPool = nil
	}
	if r.dispatchPool != nil {
		r.dispatchPool.Close()
		r.dispatchPool = nil
	}
	if r.cmd == nil || r.cmd.Process == nil || r.done == nil {
		return
	}
	exitedBeforeStop := !r.running()
	if !exitedBeforeStop {
		_ = r.cmd.Process.Signal(syscall.SIGCONT)
		if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("stop daemon reader helper: %v", err)
		}
		timer := time.NewTimer(waitBound(t, 45*time.Second))
		defer timer.Stop()
		select {
		case <-r.done:
		case <-timer.C:
			_ = r.cmd.Process.Kill()
			<-r.done
			t.Errorf("daemon reader helper needed SIGKILL after SIGTERM (%v):\n%s", r.waitErr, r.LogTail(80))
			return
		}
	}
	<-r.done
	if r.waitErr != nil {
		when := "after SIGTERM"
		if exitedBeforeStop {
			when = "before Stop"
		}
		t.Errorf("daemon reader helper exited %s: %v:\n%s", when, r.waitErr, r.LogTail(80))
	}
}

// RecordBinaries hashes the compiled daemon test helper binary into v.
func (r *Readers) RecordBinaries(t testing.TB, v *Verdict) {
	t.Helper()
	v.BinarySHA256["daemon-readers-test"] = r.BinarySHA256
}

// Await waits until BOTH the daemon and Dispatch's merge window have recorded
// the given checks settlement envelope, verifies identity and once-only
// application in head_run.steps, records the observation, and fails on error.
func (r *Readers) Await(t testing.TB, envelope contracts.Envelope, sequence uint64) ReadersObservation {
	t.Helper()
	obs, err := r.AwaitBounded(t, envelope, sequence, 45*time.Second)
	if err != nil {
		t.Fatalf("readers did not record settlement seq=%d event_id=%s: %v\ndaemon:\n%s\ndispatch:\n%s",
			sequence, envelope.EventID, err, r.LogTail(80), r.Stack.Dispatch().LogTail(80))
	}
	return obs
}

// AwaitBounded is Await with an explicit timeout and non-fatal error return so
// negative controls can capture exact refusal observations before failing.
func (r *Readers) AwaitBounded(t testing.TB, envelope contracts.Envelope, sequence uint64, timeout time.Duration) (ReadersObservation, error) {
	t.Helper()
	var sum cistore.Summary
	if err := json.Unmarshal([]byte(envelope.Payload), &sum); err != nil {
		return ReadersObservation{}, fmt.Errorf("decode settlement summary: %w", err)
	}
	number, err := strconv.Atoi(sum.Number)
	if err != nil || number <= 0 {
		return ReadersObservation{}, fmt.Errorf("invalid settlement PR number %q", sum.Number)
	}
	var lastObs ReadersObservation
	var lastErr error
	ok := testwait.Holds(waitBound(t, timeout), 150*time.Millisecond, func() bool {
		dState, dErr := r.ReadDaemon(sum.Repo, number, envelope.EventID, sum.SHA, int64(sum.Generation), sum.Snapshot)
		if dErr != nil {
			lastErr = dErr
			return false
		}
		wState, wErr := r.ReadWindow(sum.Repo, number, sum.SHA)
		if wErr != nil {
			lastErr = wErr
			return false
		}
		lastObs = ReadersObservation{
			ObservedAt:    time.Now().UTC(),
			Sequence:      sequence,
			Subject:       envelope.Topic,
			EventID:       envelope.EventID,
			SourceEventID: envelope.SourceEventID,
			DedupeKey:     envelope.DedupeKey,
			Repo:          sum.Repo,
			Number:        number,
			SHA:           sum.SHA,
			Generation:    sum.Generation,
			Snapshot:      sum.Snapshot,
			Daemon:        dState,
			Window:        wState,
		}
		daemonMatched := dState.ProcessedEventCount == 1 &&
			dState.CheckedHead == sum.SHA &&
			dState.HeadRunSettlementMatches == 1 &&
			(dState.Generation > int64(sum.Generation) || (dState.Generation == int64(sum.Generation) && dState.Snapshot == sum.Snapshot))
		windowMatched := wState.Present && !wState.Unread &&
			(wState.Generation > sum.Generation || (wState.Generation == sum.Generation && wState.Snapshot == sum.Snapshot))
		return daemonMatched && windowMatched
	})
	if lastObs.EventID == "" {
		lastObs = ReadersObservation{
			ObservedAt:    time.Now().UTC(),
			Sequence:      sequence,
			Subject:       envelope.Topic,
			EventID:       envelope.EventID,
			SourceEventID: envelope.SourceEventID,
			DedupeKey:     envelope.DedupeKey,
			Repo:          sum.Repo,
			Number:        number,
			SHA:           sum.SHA,
			Generation:    sum.Generation,
			Snapshot:      sum.Snapshot,
		}
		if dState, dErr := r.ReadDaemon(sum.Repo, number, envelope.EventID, sum.SHA, int64(sum.Generation), sum.Snapshot); dErr == nil {
			lastObs.Daemon = dState
		}
		if wState, wErr := r.ReadWindow(sum.Repo, number, sum.SHA); wErr == nil {
			lastObs.Window = wState
		}
	}
	r.observations = append(r.observations, lastObs)
	if !ok {
		if lastErr != nil {
			return lastObs, lastErr
		}
		return lastObs, fmt.Errorf("timed out after %s waiting for both readers (daemon processed=%d gen=%d snap=%q matches=%d; window present=%t gen=%d snap=%q unread=%t)",
			timeout, lastObs.Daemon.ProcessedEventCount, lastObs.Daemon.Generation, lastObs.Daemon.Snapshot, lastObs.Daemon.HeadRunSettlementMatches,
			lastObs.Window.Present, lastObs.Window.Generation, lastObs.Window.Snapshot, lastObs.Window.Unread)
	}
	return lastObs, nil
}

// ReadDaemon queries processed_events, pull_requests (including head_run) and
// consumer_positions directly from the daemon's Postgres database.
func (r *Readers) ReadDaemon(repo string, number int, eventID, sha string, generation int64, snapshot string) (ReadersDaemonState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var state ReadersDaemonState
	if eventID != "" {
		var count int
		var at *time.Time
		if err := r.daemonPool.QueryRow(ctx, `
			SELECT count(*), min(processed_at)
			FROM processed_events
			WHERE source = 'github' AND event_id = $1`, eventID).Scan(&count, &at); err != nil {
			return state, fmt.Errorf("read daemon processed_events: %w", err)
		}
		state.ProcessedEventCount = count
		state.ProcessedAt = at
	}
	var checkRunsRaw, failingRaw, cancelledRaw, headRunRaw []byte
	if err := r.daemonPool.QueryRow(ctx, `
		SELECT p.repo, p.number, p.head_sha, p.checked_head, p.generation, p.snapshot,
		       p.check_runs, p.failing, p.cancelled, p.head_run, coalesce(i.github_repo, '')
		FROM pull_requests p LEFT JOIN issues i ON i.key = p.issue
		WHERE lower(p.repo) = lower($1) AND p.number = $2`, repo, number).Scan(
		&state.Repo, &state.Number, &state.HeadSHA, &state.CheckedHead,
		&state.Generation, &state.Snapshot, &checkRunsRaw, &failingRaw, &cancelledRaw, &headRunRaw, &state.IssueGitHubRepo,
	); err != nil {
		return state, fmt.Errorf("read daemon pull_requests %s#%d: %w", repo, number, err)
	}
	if err := readersDecodeDaemonLists(&state, checkRunsRaw, failingRaw, cancelledRaw); err != nil {
		return state, fmt.Errorf("read daemon pull_requests %s#%d: %w", repo, number, err)
	}
	if len(headRunRaw) > 0 {
		var parsed struct {
			Steps []struct {
				Settlement *ReadersDaemonSettlementStep `json:"settlement"`
			} `json:"steps"`
		}
		if err := json.Unmarshal(headRunRaw, &parsed); err != nil {
			return state, fmt.Errorf("decode daemon head_run: %w", err)
		}
		for _, step := range parsed.Steps {
			if step.Settlement == nil {
				continue
			}
			state.HeadRunSteps = append(state.HeadRunSteps, *step.Settlement)
			if sha != "" && step.Settlement.Head == sha && step.Settlement.Generation == generation && step.Settlement.Snapshot == snapshot {
				state.HeadRunSettlementMatches++
			}
		}
	}
	var seq int64
	var posTime time.Time
	err := r.daemonPool.QueryRow(ctx, `
		SELECT stream_seq, stream_time
		FROM consumer_positions
		WHERE consumer = $1`, r.Consumer).Scan(&seq, &posTime)
	if err == nil {
		state.ConsumerPositionSeq = uint64(seq)
		state.ConsumerPositionTime = &posTime
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return state, fmt.Errorf("read daemon consumer_positions: %w", err)
	}
	return state, nil
}

// readersDecodeDaemonLists decodes the daemon's pull_requests columns check_runs, failing and
// cancelled into state. A column that is SQL NULL or empty leaves its field empty, and one that
// holds JSON null leaves it nil, as json.Unmarshal does. A column that does not decode into its
// field is an error naming the column, never an empty or partial list the daemon does not hold.
func readersDecodeDaemonLists(state *ReadersDaemonState, checkRuns, failing, cancelled []byte) error {
	for _, column := range []struct {
		name string
		raw  []byte
		into any
	}{
		{"check_runs", checkRuns, &state.CheckRuns},
		{"failing", failing, &state.Failing},
		{"cancelled", cancelled, &state.Cancelled},
	} {
		if len(column.raw) == 0 {
			continue
		}
		if err := json.Unmarshal(column.raw, column.into); err != nil {
			return fmt.Errorf("decode daemon %s: %w", column.name, err)
		}
	}
	return nil
}

// The daemon reader decodes check_runs, failing and cancelled as the daemon writes them, keeps a
// NULL, empty or JSON null column empty, and refuses a column whose JSON is not a list of the
// right element type, naming the column and keeping the decoder's error.
func TestReadersDaemonListsRefuseAColumnThatDoesNotDecode(t *testing.T) {
	var state ReadersDaemonState
	if err := readersDecodeDaemonLists(&state, []byte(`[{"name":"build","id":910002,"head":"abc","conclusion":"failure"}]`), []byte(`["build"]`), []byte(`[]`)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(state.CheckRuns, []ReadersDaemonCheckRun{{Name: "build", ID: 910002, Head: "abc", Conclusion: "failure"}}) ||
		!slices.Equal(state.Failing, []string{"build"}) || state.Cancelled == nil || len(state.Cancelled) != 0 {
		t.Fatalf("the daemon's lists decoded as %+v", state)
	}
	for _, empty := range [][]byte{nil, {}, []byte("null")} {
		var state ReadersDaemonState
		if err := readersDecodeDaemonLists(&state, empty, empty, empty); err != nil || state.CheckRuns != nil || state.Failing != nil || state.Cancelled != nil {
			t.Fatalf("columns %q: state=%+v error=%v, want empty lists and no error", empty, state, err)
		}
	}
	for _, row := range []struct {
		name      string
		checkRuns string
		failing   string
		cancelled string
		column    string
	}{
		{"check_runs an object", `{"name":"build"}`, `[]`, `[]`, "check_runs"},
		{"a check run's id a string", `[{"name":"build","id":"910002"}]`, `[]`, `[]`, "check_runs"},
		{"failing a string", `[]`, `"build"`, `[]`, "failing"},
		{"a failing check a number", `[]`, `[7]`, `[]`, "failing"},
		{"cancelled an object", `[]`, `[]`, `{}`, "cancelled"},
		{"cancelled not JSON", `[]`, `[]`, `[`, "cancelled"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var state ReadersDaemonState
			err := readersDecodeDaemonLists(&state, []byte(row.checkRuns), []byte(row.failing), []byte(row.cancelled))
			var typeErr *json.UnmarshalTypeError
			var syntaxErr *json.SyntaxError
			if err == nil || !strings.Contains(err.Error(), "decode daemon "+row.column+": ") || (!errors.As(err, &typeErr) && !errors.As(err, &syntaxErr)) {
				t.Fatalf("error = %v, want one that names %s and keeps the decoder's error", err, row.column)
			}
		})
	}
}

// ReadWindow queries pull_request_window_checks directly from Dispatch's
// Postgres database for (repo, number, headSHA).
func (r *Readers) ReadWindow(repo string, number int, headSHA string) (ReadersWindowState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var state ReadersWindowState
	var raw []byte
	var updated time.Time
	err := r.dispatchPool.QueryRow(ctx, `
		SELECT repo, number, head_sha, settlement, failed_checks, unread, updated_at
		FROM pull_request_window_checks
		WHERE repo = $1 AND number = $2 AND head_sha = $3`, repo, number, headSHA).Scan(
		&state.Repo, &state.Number, &state.HeadSHA, &raw, &state.FailedChecks, &state.Unread, &updated,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("read pull_request_window_checks: %w", err)
	}
	state.Present = true
	state.UpdatedAt = &updated
	if err := json.Unmarshal(raw, &state.Settlement); err != nil {
		return state, fmt.Errorf("decode pull_request_window_checks settlement: %w", err)
	}
	state.Generation = state.Settlement.Generation
	state.Snapshot = state.Settlement.Snapshot
	state.CheckRuns = state.Settlement.CheckRuns
	return state, nil
}

// LogTail returns the sanitized tail of the daemon helper log.
func (r *Readers) LogTail(lines int) string {
	data, err := os.ReadFile(r.LogPath)
	if err != nil {
		return "[daemon reader log unavailable]"
	}
	all := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if lines > 0 && len(all) > lines {
		all = all[len(all)-lines:]
	}
	return r.sanitize(strings.Join(all, "\n"))
}

// FullLog returns the sanitized daemon helper log for explicit artifact export
// and refusal inspection.
func (r *Readers) FullLog() string {
	data, err := os.ReadFile(r.LogPath)
	if err != nil {
		return ""
	}
	return r.sanitize(string(data))
}

// Export writes an explicit allowlist of sanitized reader artifacts to
// <exportDir>/readers-artifacts/{daemon.log,observations.json,launch.json,readiness.json}.
// Private seed files, token files, input files and raw Stack.Dir are never exported.
func (r *Readers) Export(t testing.TB) {
	t.Helper()
	dir := filepath.Join(r.exportDir, "readers-artifacts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Errorf("create readers artifacts dir: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "daemon.log"), []byte(r.FullLog()), 0o600); err != nil {
		t.Errorf("export sanitized daemon.log: %v", err)
	}
	writeJSON(t, filepath.Join(dir, "observations.json"), r.observations)
	launch := map[string]any{
		"binary_name":   "daemon-readers-test",
		"binary_sha256": r.BinarySHA256,
		"argv":          r.Argv,
		"repo":          r.Repo,
		"heads":         r.Heads,
		"startup":       "production daemon run via TestIntakeNativeReaderProcess",
		"stand_ins":     []string{"GitHub API and App credentials", "worker runtime"},
	}
	if r.fixture != nil {
		launch["github_fixture_requests"] = r.fixture.snapshot()
	}
	writeJSON(t, filepath.Join(dir, "launch.json"), launch)
	writeJSON(t, filepath.Join(dir, "readiness.json"), r.readiness)
}

var (
	readersPEMBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]+-----.*?-----END [A-Z0-9 ]+-----`)
	readersBearer   = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._~+/=-]+`)
)

func (r *Readers) sanitize(text string) string {
	for _, secret := range r.secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[credential withheld]")
		}
	}
	text = readersPEMBlock.ReplaceAllString(text, "[private key withheld]")
	text = readersBearer.ReplaceAllString(text, "Bearer [token withheld]")
	text = jwtToken.ReplaceAllString(postgresURL.ReplaceAllString(text, "[database URL withheld]"), "[token withheld]")
	return text
}

func readersExportBase(fallback string) string {
	if run := os.Getenv("RUN"); run != "" {
		return run
	}
	return fallback
}

func readersRepoRoot(t testing.TB) string {
	t.Helper()
	dir, err := testcheckout.Find()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if info, err := os.Stat(filepath.Join(dir, "go.work")); err == nil && !info.IsDir() {
			return dir
		}
		next := filepath.Dir(dir)
		if next == dir {
			t.Fatal("cannot locate repository root go.work")
		}
		dir = next
	}
}

func readersDaemonBinary(t testing.TB, repoRoot string) string {
	t.Helper()
	if prebuilt := strings.TrimSpace(os.Getenv(readersDaemonTestBinEnv)); prebuilt != "" {
		info, err := os.Stat(prebuilt)
		if err != nil || info.IsDir() {
			t.Fatalf("%s=%q is not an executable file: %v", readersDaemonTestBinEnv, prebuilt, err)
		}
		return prebuilt
	}
	readersDaemonBuildOnce.Do(func() {
		// The harness's TestMain points TMPDIR at its private build root, which it removes at exit.
		dir, err := os.MkdirTemp("", "readers-daemon-")
		if err != nil {
			readersDaemonBuildErr = fmt.Errorf("make the daemon native reader build directory: %w", err)
			return
		}
		out := filepath.Join(dir, "readers-daemon-intake-harness.test")
		cmd := exec.Command("go", "test", "-p=1", "-c", "-tags=intake_harness", "-o", out, "./internal/daemon")
		cmd.Dir = filepath.Join(repoRoot, "packages", "daemon")
		cmd.Env = append(os.Environ(), "GOWORK="+filepath.Join(repoRoot, "go.work"), "GOMAXPROCS=2", "GOGC=20")
		output, err := cmd.CombinedOutput()
		if err != nil {
			readersDaemonBuildErr = fmt.Errorf("compile daemon native reader test binary: %w\n%s", err, string(output))
			return
		}
		readersDaemonBuildPath = out
	})
	if readersDaemonBuildErr != nil {
		t.Fatal(readersDaemonBuildErr)
	}
	return readersDaemonBuildPath
}

func readersHashFile(t testing.TB, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	hash := sha256.New()
	_, readErr := io.Copy(hash, f)
	closeErr := f.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("hash %s: read=%v close=%v", path, readErr, closeErr)
	}
	return hex.EncodeToString(hash.Sum(nil))
}
