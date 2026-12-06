package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/deepjobs"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

var deepTestCommit = strings.Repeat("d", 40)

func deepTestArgs() []string {
	return []string{
		"--mode", "enroll", "--provider", "projects/example/locations/global/workloadIdentityPools/example/providers/example",
		"--gcp-service-account", "submitter@example.iam.gserviceaccount.com", "--gcp-project", "example-project",
		"--cluster-location", "example-region", "--cluster", "example-cluster", "--namespace", "example",
		"--compute-class", "example-class", "--job-service-account", "example-job", "--checkpoint-bucket", "example-bucket",
		"--ephemeral-storage", "100Gi", "--checkpoint-mount-option", "implicit-dirs",
	}
}

func TestDeepJobsRequiredFlagsFailBeforeCatalogOrNetwork(t *testing.T) {
	for _, flag := range []string{"mode", "provider", "gcp-service-account", "gcp-project", "cluster-location", "cluster", "namespace", "compute-class", "job-service-account", "checkpoint-bucket", "ephemeral-storage"} {
		t.Run(flag, func(t *testing.T) {
			args := deepTestArgs()
			index := slices.Index(args, "--"+flag)
			args[index+1] = ""
			var stdout, stderr bytes.Buffer
			if code := execute(t.TempDir(), append([]string{"deep-jobs"}, args...), &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "--"+flag) {
				t.Fatalf("empty --%s: exit=%d stdout=%q stderr=%q", flag, code, &stdout, &stderr)
			}
		})
	}
	for _, extra := range [][]string{
		{"--row", "row"}, {"--row", "row", "--model", "lock", "--model", "other"},
		{"--commit", "short"}, {"--image", ""}, {"--checkpoint-prefix", "../outside"}, {"--mode", "unknown"}, {"unexpected"},
	} {
		var stdout, stderr bytes.Buffer
		args := append(append([]string{"deep-jobs"}, deepTestArgs()...), extra...)
		if code := execute(t.TempDir(), args, &stdout, &stderr); code != 2 || stdout.Len() != 0 {
			t.Fatalf("%v: exit=%d stdout=%q stderr=%q", extra, code, &stdout, &stderr)
		}
	}
}

func deepHeadGit(t *testing.T) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	stubGit(t, "if [ \"$*\" = 'rev-parse HEAD' ]; then echo "+deepTestCommit+"; else exec \""+git+"\" \"$@\"; fi\n")
}

func TestDeepJobsSelectsDeepModelsAndRowsBeforeAuthentication(t *testing.T) {
	root := rowsLockRepo(t)
	deepHeadGit(t)
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "")
	for _, tc := range []struct {
		extra []string
		want  string
	}{
		{nil, "permissions: id-token: write"},
		{[]string{"--model", "absent"}, "not a deep exhaustive Quint model"},
		{[]string{"--model", "lock", "--row", "absent"}, "has no deep row"},
	} {
		var stdout, stderr bytes.Buffer
		args := append(append([]string{"deep-jobs"}, deepTestArgs()...), tc.extra...)
		if code := execute(root, args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
			t.Fatalf("%v: exit=%d stdout=%q stderr=%q", tc.extra, code, &stdout, &stderr)
		}
	}
}

func TestDeepJobsExcludesFamiliesAndNonQuintModels(t *testing.T) {
	catalog := strings.Replace(ciCatalog(), `"deep":{"simulate":{"samples":1,"steps":1}}`, `"deep":{"exhaustive":{"workers":1,"heap":"1G"}}`, 1)
	root := ciRepo(t, catalog)
	m, err := manifest.Load(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := deepModelIDs(m.Models(), nil)
	if err != nil || !slices.Equal(ids, []string{"lock"}) {
		t.Fatalf("default selection=%v, %v", ids, err)
	}
	if _, err := deepModelIDs(m.Models(), []string{"lean"}); err == nil {
		t.Fatal("Lean model was accepted")
	}
	family := strings.Replace(catalog, `"inputs":[]`, `"inputs":[{"family":"approved","path":"shards/approved_{shard}.qnt","shards":16,"depth":"deep","use":"tlc-main","timeout":"75m"}]`, 1)
	m, err = manifest.Load(context.Background(), ciRepo(t, family))
	if err != nil {
		t.Fatal(err)
	}
	if ids, err := deepModelIDs(m.Models(), nil); err != nil || len(ids) != 0 {
		t.Fatalf("family default selection=%v, %v", ids, err)
	}
	if _, err := deepModelIDs(m.Models(), []string{"lock"}); err == nil {
		t.Fatal("family model was accepted")
	}
}

// This runs the real command, identity exchange, discovered TLS transport, API clients,
// row renderer and summary writer against HTTP fakes; no cloud or Kubernetes Job is created.
func TestDeepJobsCommandEndToEnd(t *testing.T) {
	root := rowsLockRepo(t)
	deepHeadGit(t)
	for _, mode := range []string{"enroll", "reconcile"} {
		for _, tc := range []struct {
			outcome string
			dry     bool
		}{{}, {outcome: "pass"}, {outcome: "fail"}, {outcome: "noresult"}, {dry: true}} {
			name := tc.outcome
			if tc.dry {
				name = "dry-run"
			}
			t.Run(mode+"/"+name, func(t *testing.T) {
				outcome, dry := tc.outcome, tc.dry
				var posts int
				kube := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.Header.Get("Authorization") != "Bearer <access>" {
						t.Error("Kubernetes token missing")
					}
					if req.Method == http.MethodGet {
						fmt.Fprint(w, `{"items":[]}`)
						return
					}
					posts++
					var job map[string]any
					if err := json.NewDecoder(req.Body).Decode(&job); err != nil {
						t.Error(err)
					}
					annotations := job["metadata"].(map[string]any)["annotations"].(map[string]any)
					if annotations["formal-model/commit"] != deepTestCommit || annotations["formal-model/row"] != "bounded" {
						t.Error("command rendered the wrong row or commit")
					}
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{}`)
				}))
				defer kube.Close()
				ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: kube.Certificate().Raw})
				google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					switch {
					case req.URL.Path == "/oidc":
						fmt.Fprint(w, `{"value":"<jwt>"}`)
					case req.URL.Path == "/v1/token":
						fmt.Fprint(w, `{"access_token":"<sts>"}`)
					case strings.HasSuffix(req.URL.Path, ":generateAccessToken"):
						fmt.Fprint(w, `{"accessToken":"<access>"}`)
					case strings.HasPrefix(req.URL.Path, "/v1/projects/"):
						json.NewEncoder(w).Encode(map[string]any{"endpoint": strings.TrimPrefix(kube.URL, "https://"), "masterAuth": map[string]string{"clusterCaCertificate": base64.StdEncoding.EncodeToString(ca)}})
					case req.URL.Path == "/storage/v1/b/example-bucket/o":
						fmt.Fprint(w, `{"items":[]}`)
					case strings.HasPrefix(req.URL.Path, "/storage/v1/b/example-bucket/o/"):
						if strings.HasSuffix(req.URL.Path, "/started.json") || outcome == "" {
							http.NotFound(w, req)
						} else {
							json.NewEncoder(w).Encode(deepjobs.Outcome{Model: "lock", Depth: "deep", Row: "bounded", Commit: deepTestCommit, Status: outcome})
						}
					default:
						t.Errorf("unexpected Google API %s", req.URL.Path)
						http.NotFound(w, req)
					}
				}))
				defer google.Close()
				t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", google.URL+"/oidc")
				t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "<request>")
				var stdout bytes.Buffer
				command := newDeepJobsWithGoogle(root, &stdout, func() *deepjobs.Google {
					return &deepjobs.Google{HTTP: google.Client(), STSBase: google.URL, IAMBase: google.URL, ContainerBase: google.URL, GCSBase: google.URL}
				})
				args := append(deepTestArgs(), "--mode", mode, "--model", "lock", "--row", "bounded")
				if dry {
					args = append(args, "--dry-run")
				}
				if mode == "reconcile" {
					args = append(args, "--commit", strings.ToUpper(deepTestCommit))
				}
				summary := filepath.Join(t.TempDir(), "summary.md")
				command.SetArgs(append(args, "--summary", summary))
				err := command.ExecuteContext(context.Background())
				wantState := outcome
				wantPosts := 0
				if outcome == "" {
					wantState, wantPosts = "submitted", 1
				}
				if dry {
					wantState, wantPosts = "would-submit", 0
				}
				if outcome == "fail" || outcome == "noresult" {
					var status runExit
					if !errors.As(err, &status) || int(status) != 1 {
						t.Fatalf("terminal outcome exit=%v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				data, readErr := os.ReadFile(summary)
				if readErr != nil || !strings.Contains(string(data), "| "+wantState+" |") || !strings.Contains(stdout.String(), "\t"+wantState+"\t") || posts != wantPosts {
					t.Fatalf("stdout=%q summary=%q posts=%d err=%v", &stdout, data, posts, readErr)
				}
			})
		}
	}
}

func TestDeepArchivePreservesFilesAndLinksAndRejectsEscapes(t *testing.T) {
	for _, escape := range []bool{false, true} {
		t.Run(fmt.Sprint(escape), func(t *testing.T) {
			dir := t.TempDir()
			archive := filepath.Join(dir, "example.tar")
			file, err := os.Create(archive)
			if err != nil {
				t.Fatal(err)
			}
			writer := tar.NewWriter(file)
			name := "script.sh"
			if escape {
				name = "../outside"
			}
			for _, entry := range []struct {
				header tar.Header
				body   string
			}{
				{tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o700, Size: 4}, "text"},
				{tar.Header{Name: "link.sh", Typeflag: tar.TypeSymlink, Linkname: "script.sh"}, ""},
			} {
				if err := writer.WriteHeader(&entry.header); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Write([]byte(entry.body)); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			tree := filepath.Join(dir, "tree")
			if err := os.Mkdir(tree, 0o700); err != nil {
				t.Fatal(err)
			}
			err = extractDeepArchive(context.Background(), tree, archive)
			if escape {
				if err == nil {
					t.Fatal("archive escaped its temporary checkout")
				}
				if _, err := os.Stat(filepath.Join(dir, "outside")); !os.IsNotExist(err) {
					t.Fatal("archive wrote outside its checkout")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(filepath.Join(tree, "link.sh"))
				if err != nil || string(data) != "text" {
					t.Fatalf("archive content=%q, %v", data, err)
				}
			}
		})
	}
}

func TestDeepCatalogLoadsHistoricalArchiveOnce(t *testing.T) {
	current := runRepo(t, lockCatalog)
	oldRoot := rowsLockRepo(t)
	manifestPath := filepath.Join(oldRoot, manifest.Path)
	document, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var historical struct {
		Schema int              `json:"schema"`
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(document, &historical); err != nil {
		t.Fatal(err)
	}
	other := maps.Clone(historical.Models[0])
	other["id"] = "other"
	historical.Models = append(historical.Models, other)
	document, err = json.Marshal(historical)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, document, 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "old.tar")
	var data bytes.Buffer
	writer := tar.NewWriter(&data)
	err = filepath.Walk(oldRoot, func(name string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || name == oldRoot {
			return walkErr
		}
		relative, err := filepath.Rel(oldRoot, name)
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(relative)
		if err := writer.WriteHeader(header); err != nil {
			return err
		}
		if !info.IsDir() {
			content, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			_, err = writer.Write(content)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archive, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := manifest.Load(context.Background(), current)
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("MODEL_TEST_ARCHIVE", archive)
	stubGit(t, `case "$1" in
cat-file) exit 0;;
archive) cp "$MODEL_TEST_ARCHIVE" "${3#--output=}";;
fetch) exit 99;;
*) exec "`+git+`" "$@";;
esac
`)
	head, older := strings.Repeat("a", 40), strings.Repeat("b", 64)
	loader := deepCatalogs{root: current, catalogs: map[string][]manifest.Model{head: catalog.Models()}}
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)
	_, rows, err := loader.rows(context.Background(), older, "lock")
	if err != nil || len(rows) != 3 || rows[1].Name != "live" {
		t.Fatalf("historical rows = %v, %v", rows, err)
	}
	if entries, err := os.ReadDir(temporary); err != nil || len(entries) != 0 {
		t.Fatalf("historical archive or checkout retained after loading: %v, %v", entries, err)
	}
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	// Both models' rows must remain usable after their source archive and checkout are gone.
	for _, id := range []string{"other", "lock"} {
		model, rows, err := loader.rows(context.Background(), older, id)
		if err != nil || model.ID != id || len(rows) != 3 || rows[1].Name != "live" || !rows[1].Continues || rows[1].Heap != "6G" || rows[1].Bound.Sign() <= 0 {
			t.Fatalf("cached historical model %s = %+v, rows=%v, err=%v", id, model, rows, err)
		}
	}
	if entries, err := os.ReadDir(temporary); err != nil || len(entries) != 0 {
		t.Fatalf("cache access recreated historical inputs: %v, %v", entries, err)
	}
}

func TestDeepCatalogRemovesTemporaryInputsOnErrors(t *testing.T) {
	for _, stage := range []string{"archive", "extract", "manifest"} {
		t.Run(stage, func(t *testing.T) {
			temporary := t.TempDir()
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("MODEL_TEST_FAILURE", stage)
			stubGit(t, `case "$1" in
cat-file) exit 0;;
archive)
  output="${3#--output=}"
  case "$MODEL_TEST_FAILURE" in
    archive) printf partial > "$output"; exit 1;;
    extract) printf invalid > "$output";;
    manifest) : > "$output";;
  esac;;
*) exec "`+git+`" "$@";;
esac
`)
			loader := deepCatalogs{root: runRepo(t, lockCatalog), catalogs: map[string][]manifest.Model{}}
			t.Setenv("TMPDIR", temporary)
			if _, _, err := loader.rows(context.Background(), deepTestCommit, "lock"); err == nil {
				t.Fatal("historical load error was accepted")
			}
			after, err := os.ReadDir(temporary)
			if err != nil || len(after) != 0 || len(loader.catalogs) != 0 {
				t.Fatalf("failed load retained temporary inputs or metadata: entries=%v cached=%v err=%v", after, loader.catalogs, err)
			}
		})
	}
}
