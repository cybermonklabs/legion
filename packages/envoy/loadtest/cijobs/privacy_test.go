package cijobs

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var fixtureURL = regexp.MustCompile(`https?://[^\s<>"` + "`" + `\\]+`)

func opaqueName(s string) bool {
	switch s {
	case "Codertocat", "Codertocat/Hello-World", "Octocoders", "codebytere", "electron", "electron/electron", "github/hello-world", "lineville", "lineville/elastic-machines-testing", "octo-org", "octo-org/octo-repo", "octocat", "renovate[bot]", "wolfy1339", "wolfy1339/github-events-schemas", "electron-cation", "octocoders-linter", "super-duper", "renovate":
		return true
	}
	return s == "" || s == "cybermonklabs" || s == "cybermonklabs/legion" || s == "octokit" || s == "github-actions" || s == "github-actions[bot]" || s == "github" || strings.HasPrefix(s, "owner-") || strings.HasPrefix(s, "repo-") || strings.HasPrefix(s, "user-") || strings.HasPrefix(s, "app-") || strings.HasPrefix(s, "environment-") || strings.HasPrefix(s, "name-")
}

// capturedNameProblems checks identities where the writers put them, not a list of today's
// private accounts. URLs and infrastructure keys are checked even when nested in a payload.
func capturedNameProblems(root string) []string {
	var problems []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			problems = append(problems, err.Error())
			return nil
		}
		if d.IsDir() {
			return nil
		}
		b, e := os.ReadFile(path)
		if e != nil {
			problems = append(problems, e.Error())
			return nil
		}
		fail := func(s string) { problems = append(problems, fmt.Sprintf("%s: %s", path, s)) }
		text := string(b)
		for _, u := range fixtureURL.FindAllString(text, -1) {
			v, e := url.Parse(strings.TrimRight(u, ".,);'"))
			if e != nil {
				continue
			}
			host := v.Hostname()
			switch host {
			case "api.github.com", "github.com", "docs.github.com", "monitoring.googleapis.com", "example.invalid", "example.com", "127.0.0.1", "localhost", "alambic.github.com", "avatars.githubusercontent.com", "avatars0.githubusercontent.com", "avatars1.githubusercontent.com", "avatars2.githubusercontent.com", "avatars3.githubusercontent.com", "electronjs.org", "help.github.com", "octocoders.io", "super-duper.example.com":
			default:
				if !strings.HasSuffix(host, ".example.invalid") {
					fail("unapproved URL host " + host)
				}
			}
			parts := strings.Split(strings.Trim(v.Path, "/"), "/")
			if host == "monitoring.googleapis.com" {
				for i, part := range parts {
					if part == "projects" && i+1 < len(parts) && parts[i+1] != "" && !strings.HasPrefix(parts[i+1], "project-") && parts[i+1] != "example-project" {
						fail("Cloud project " + parts[i+1])
					}
				}
			}
			if host == "api.github.com" && len(parts) >= 3 && parts[0] == "repos" {
				if !opaqueName(parts[1]+"/"+parts[2]) && !strings.HasPrefix(parts[1], "owner-") {
					fail("URL repository " + parts[1] + "/" + parts[2])
				}
			}
			if host == "github.com" && len(parts) >= 1 {
				if len(parts) >= 2 && parts[0] == "apps" {
					if !opaqueName(parts[1]) {
						fail("App " + parts[1])
					}
				} else if !opaqueName(parts[0]) && parts[0] != "<owner>" && parts[0] != "<owner" {
					fail("URL owner " + parts[0])
				}
			}
		}
		var value any
		body := b
		if strings.HasPrefix(text, "HTTP/") {
			if a, e := ParseHTTP(b); e == nil {
				body = a.Body
			}
		}
		decoder := json.NewDecoder(strings.NewReader(string(body)))
		for decoder.Decode(&value) == nil {
			var visit func(any, string)
			visit = func(v any, key string) {
				switch x := v.(type) {
				case map[string]any:
					for k, y := range x {
						if s, ok := y.(string); ok {
							switch k {
							case "login", "owner", "full_name", "app_slug":
								if !opaqueName(s) {
									fail(k + " " + s)
								}
							case "project_id", "cluster_name", "node_name", "pod_name", "logName", "project", "process", "cluster", "pod", "node":
								if s != "" && !strings.HasPrefix(s, "project-") && !strings.HasPrefix(s, "cluster-") && !strings.HasPrefix(s, "node-") && !strings.HasPrefix(s, "server-") && !strings.HasPrefix(s, "host-") {
									fail(k + " " + s)
								}
							}
						}
						visit(y, k)
					}
				case string:
					if strings.HasPrefix(x, "HTTP/") {
						if answer, err := ParseHTTP([]byte(x)); err == nil {
							var nested any
							if json.Unmarshal(answer.Body, &nested) == nil {
								visit(nested, key)
							}
						}
					}
				case []any:
					for _, y := range x {
						visit(y, key)
					}
				}
			}
			visit(value, "")
		}
		return nil
	})
	return problems
}

func TestNoCapturedFixtureNamesAPrivateAccount(t *testing.T) {
	t.Parallel()
	if problems := capturedNameProblems(filepath.Join("testdata", "captured")); len(problems) > 0 {
		t.Fatalf("captured identities:\n%s", strings.Join(problems, "\n"))
	}
	temp := t.TempDir()
	var repositories struct {
		Repositories []struct {
			FullName string `json:"full_name"`
		} `json:"repositories"`
	}
	original := fixture(t, "installation-repositories.json")
	answer, err := ParseHTTP(original)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(answer.Body, &repositories); err != nil || len(repositories.Repositories) == 0 {
		t.Fatal("repository fixture must have one repository", err)
	}
	copyWithPrivateName := strings.Replace(string(original), repositories.Repositories[0].FullName, "restricted-account/restricted-repository", 1)
	if e := os.WriteFile(filepath.Join(temp, "leak.json"), []byte(copyWithPrivateName), 0600); e != nil {
		t.Fatal(e)
	}
	if len(capturedNameProblems(temp)) == 0 {
		t.Fatal("private repository negative control passed")
	}
	for _, row := range []struct{ name, body string }{
		{"unlisted account", `{"user":{"login":"restricted-account"}}`},
		{"owner profile URL", `{"url":"https://github.com/restricted-account"}`},
		{"Cloud project URL", `{"url":"https://monitoring.googleapis.com/v3/projects/restricted-cloud-project/timeSeries"}`},
		{"JSON lines infrastructure", "{\"msg\":\"first\"}\n{\"project_id\":\"restricted-cloud-project\"}\n"},
		{"encoded HTTP response array", `["HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{\"user\":{\"login\":\"restricted-account\"}}"]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "fixture.json"), []byte(row.body), 0600); err != nil {
				t.Fatal(err)
			}
			if len(capturedNameProblems(dir)) == 0 {
				t.Fatal("private identity negative control passed")
			}
		})
	}
}
