//go:build intake_harness && unix

package harness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/proctest"
)

type fixtureRoute struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Query   string              `json:"query,omitempty"`
	File    string              `json:"file"`
	Headers map[string][]string `json:"headers,omitempty"`
}

type captureProvenance struct {
	File    string `json:"file"`
	Source  string `json:"source"`
	Request string `json:"request"`
}

type capturedStatus struct {
	SHA        string `json:"sha"`
	URL        string `json:"url"`
	CommitURL  string `json:"commit_url"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	} `json:"repository"`
}

type capturedChecks struct {
	Runs   []capturedCheck `json:"check_runs"`
	Suites []capturedCheck `json:"check_suites"`
}

type capturedCheck struct {
	HeadSHA      string `json:"head_sha"`
	PullRequests []struct {
		Number int64 `json:"number"`
	} `json:"pull_requests"`
}

var captureCommand = regexp.MustCompile("(?m)^- Command: `gh api -i '([^']+)'`")
var nextCapturePage = regexp.MustCompile(`(?:^|,)\s*<([^>]+)>;\s*rel="next"`)

// captureRoute takes its route from the capture's source record, not a second
// list of repository names or SHAs. The stand serves the original file unchanged.
func (s *Stack) captureRoute(t testing.TB, file string, body any) (fixtureRoute, http.Header, captureProvenance) {
	t.Helper()
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(proctest.GitHubCapture(file))), nil)
	if err != nil {
		t.Fatalf("read captured response %s: %v", file, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("capture %s answers %d, not 200", file, response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(body); err != nil {
		t.Fatalf("decode captured response %s: %v", file, err)
	}
	path := filepath.Join(s.module, "internal/intake/github/testdata", file)
	sidecar := path + ".source.md"
	data, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	command := captureCommand.FindSubmatch(data)
	if len(command) != 2 {
		t.Fatalf("capture source %s lacks one recorded request", sidecar)
	}
	request, err := url.Parse(string(command[1]))
	if err != nil || request.IsAbs() || request.Path == "" {
		t.Fatalf("capture source %s has no relative API request", sidecar)
	}
	return fixtureRoute{Method: http.MethodGet, Path: "/" + strings.TrimPrefix(request.Path, "/"), File: path}, response.Header,
		captureProvenance{File: path, Source: sidecar, Request: string(command[1])}
}

func (s *Stack) fixtureRoutes(t testing.TB) {
	t.Helper()
	s.FixtureDir = filepath.Join(s.Dir, "github-fixtures")
	if err := os.Mkdir(s.FixtureDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var routes []fixtureRoute
	var captures []captureProvenance
	var open capturedStatus
	pulls := map[int64]bool{}
	for _, prefix := range []string{"head-open", "head-merged", "head-two-pages"} {
		var head capturedStatus
		status, _, source := s.captureRoute(t, prefix+"-status.txt", &head)
		captures = append(captures, source)
		commit, err := url.Parse(head.CommitURL)
		if err != nil || head.SHA == "" || head.Repository.FullName == "" || head.Repository.ID == 0 || !strings.HasSuffix(commit.Path, "/commits/"+head.SHA) || status.Path != commit.Path+"/status" {
			t.Fatalf("capture %s status identity differs from its recorded request", prefix)
		}
		routes = append(routes, status)
		for _, suffix := range []string{"check-runs", "check-suites", "statuses"} {
			file := prefix + "-" + suffix
			if prefix == "head-two-pages" && suffix == "check-runs" {
				file += "-page-1"
			}
			var checks capturedChecks
			var statuses []json.RawMessage
			var body any = &checks
			if suffix == "statuses" {
				body = &statuses
			}
			route, headers, source := s.captureRoute(t, file+".txt", body)
			if route.Path != commit.Path+"/"+suffix {
				t.Fatalf("capture %s request names another repository or head", file)
			}
			captures = append(captures, source)
			routes = append(routes, route)
			checkHead(t, file, head.SHA, checks)
			if prefix == "head-open" && suffix == "check-runs" {
				open = head
				for _, run := range checks.Runs {
					for _, pull := range run.PullRequests {
						if pull.Number > 0 {
							pulls[pull.Number] = true
						}
					}
				}
			}
			if prefix == "head-two-pages" && suffix == "check-runs" {
				link := nextCapturePage.FindStringSubmatch(headers.Get("Link"))
				if len(link) != 2 {
					t.Fatalf("capture %s lacks its next-page Link", file)
				}
				next, err := url.Parse(link[1])
				if err != nil || next.Path != fmt.Sprintf("/repositories/%d/commits/%s/check-runs", head.Repository.ID, head.SHA) || next.RawQuery == "" {
					t.Fatalf("capture %s next page names another repository or head", file)
				}
				var page capturedChecks
				route, _, source := s.captureRoute(t, prefix+"-check-runs-page-2.txt", &page)
				if route.Path != commit.Path+"/check-runs" {
					t.Fatal("second check-runs capture source names another head")
				}
				checkHead(t, route.File, head.SHA, page)
				// GitHub's Link uses the numeric repository route. Preserve that
				// path and query rather than reconstructing its captured identity.
				route.Path, route.Query = next.Path, next.RawQuery
				routes = append(routes, route)
				captures = append(captures, source)
			}
		}
	}
	if open.Repository.FullName == "" || len(pulls) == 0 {
		t.Fatal("open-head capture names no repository and pull request")
	}
	listed := make([]any, 0, len(pulls))
	numbers := make([]int64, 0, len(pulls))
	for number := range pulls {
		numbers = append(numbers, number)
	}
	slices.Sort(numbers)
	for _, number := range numbers {
		listed = append(listed, map[string]any{"number": number, "state": "open", "head": map[string]string{"sha": open.SHA}, "updated_at": time.Now().UTC().Format(time.RFC3339)})
	}
	writeJSON(t, filepath.Join(s.FixtureDir, "pulls-open.json"), listed)
	writeJSON(t, filepath.Join(s.FixtureDir, "pulls-closed.json"), []any{})
	sweep := filepath.Join(s.module, "internal/intake/sweep/testdata")
	var first, second []map[string]any
	readJSON(t, filepath.Join(sweep, "app-deliveries-1.json"), &first)
	readJSON(t, filepath.Join(sweep, "app-deliveries-2.json"), &second)
	if len(first) < 2 {
		t.Fatal("delivery reference page lacks its failed-delivery row")
	}
	failure := first[1]
	deliveryID, ok := failure["id"].(float64)
	if !ok || deliveryID <= 0 {
		t.Fatal("delivery reference row lacks its numeric delivery id")
	}
	failure["delivered_at"], failure["installation_id"], failure["repository_id"], failure["status"], failure["status_code"] = time.Now().UTC().Format(time.RFC3339), 10, open.Repository.ID, "Invalid HTTP Response: 503", 503
	for _, row := range second {
		row["status"], row["status_code"], row["installation_id"] = "OK", 200, 10
	}
	writeJSON(t, filepath.Join(s.FixtureDir, "deliveries-first.json"), []any{failure})
	writeJSON(t, filepath.Join(s.FixtureDir, "deliveries-second.json"), second)
	cursor := url.Values{"cursor": {"harness-" + randomHex(t, 8)}}.Encode()
	routes = append(routes,
		fixtureRoute{Method: "GET", Path: "/app/hook/deliveries", Query: cursor, File: "deliveries-second.json"},
		fixtureRoute{Method: "GET", Path: "/app/hook/deliveries", File: "deliveries-first.json", Headers: map[string][]string{"Link": {"<https://api.github.com/app/hook/deliveries?per_page=1&" + cursor + ">; rel=\"next\""}}},
		fixtureRoute{Method: "POST", Path: "/app/hook/deliveries/" + strconv.FormatFloat(deliveryID, 'f', -1, 64) + "/attempts", File: filepath.Join(sweep, "attempts-202.txt")},
		fixtureRoute{Method: "GET", Path: "/repos/" + open.Repository.FullName + "/pulls", Query: "state=closed", File: "pulls-closed.json"},
		fixtureRoute{Method: "GET", Path: "/repos/" + open.Repository.FullName + "/pulls", Query: "state=open", File: "pulls-open.json"})
	writeJSON(t, filepath.Join(s.FixtureDir, "routes.json"), routes)
	writeJSON(t, filepath.Join(s.FixtureDir, "PROVENANCE.json"), map[string]any{
		"repository":                     open.Repository.FullName,
		"captures":                       captures,
		"delivery_source":                "internal/intake/sweep/testdata/app-deliveries-{1,2}.json",
		"constructed_first_page_fields":  []string{"delivered_at", "installation_id", "repository_id", "status", "status_code"},
		"constructed_second_page_fields": []string{"status", "status_code", "installation_id"},
		"failed_delivery_count":          1,
		"constructed_pull_listing":       map[string]any{"numbers": numbers, "sha": open.SHA, "source": "head-open-check-runs.txt"},
	})
}

func checkHead(t testing.TB, file, sha string, checks capturedChecks) {
	t.Helper()
	for _, list := range [][]capturedCheck{checks.Runs, checks.Suites} {
		for _, check := range list {
			if check.HeadSHA != sha {
				t.Fatalf("capture %s body head %q differs from route head %q", file, check.HeadSHA, sha)
			}
		}
	}
}
