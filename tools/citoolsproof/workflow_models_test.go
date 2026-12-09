//go:build citoolsproof_workflow

package citoolsproof

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

//ci:reads tools/go.mod TestModelConcurrentPublication copies the repository marker the public consumer reads
//ci:reads .github/actions/install-model-tools/* TestModelConcurrentPublication runs the real preparation and installer in a disposable checkout
//ci:reads rules/conftest/quint-pairing/* TestModelConcurrentPublication evaluates the real pairing policy before installation
//ci:builds tools/models/cmd/models TestModelConcurrentPublication runs the public models tools consumer

type armArchiveMember struct {
	name, source string
	data         []byte
	mode         int64
}

func armArchive(t *testing.T, path string, members ...armArchiveMember) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz := gzip.NewWriter(file)
	tarball := tar.NewWriter(gz)
	for _, member := range members {
		var reader io.Reader = bytes.NewReader(member.data)
		size := int64(len(member.data))
		var input *os.File
		if member.source != "" {
			input, err = os.Open(member.source)
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			info, err := input.Stat()
			if err != nil {
				t.Fatal(err)
			}
			size, reader = info.Size(), input
		}
		if err := tarball.WriteHeader(&tar.Header{Name: member.name, Mode: member.mode, Size: size, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(tarball, reader); err != nil {
			t.Fatal(err)
		}
		if input != nil {
			if err := input.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := errors.Join(tarball.Close(), gz.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
}

type armPublicationFixture struct {
	root, models, bin, realCurl string
	env                         []string
	tree                        *PayloadTree
	mu                          sync.Mutex
	requests                    map[string]int
}

// armPublicationPrepare preserves the real manifest's versions and pairing, changing only
// fixture digests/max_time in its disposable copy. The real preparation verifies a tarball
// containing the prepared native Conftest. Every model payload uses its production layout.
func armPublicationPrepare(t *testing.T) *armPublicationFixture {
	t.Helper()
	repo := wfRoot(t)
	f := &armPublicationFixture{root: t.TempDir(), requests: map[string]int{}}
	f.models = os.Getenv("CI_TOOLS_MODELS")
	if !filepath.IsAbs(f.models) {
		t.Fatal("CI_TOOLS_MODELS must name the declared public models executable")
	}
	if info, err := os.Stat(f.models); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("the declared models executable at %s is unavailable: %v", f.models, err)
	}
	for _, path := range []string{"tools/go.mod", ".github/actions/install-model-tools", ".github/scripts/ci-tools.sh", "rules/conftest/quint-pairing"} {
		dest := filepath.Join(f.root, path)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			t.Fatal(err)
		}
		if copy := wfExec(t, 10*time.Second, repo, nil, "cp", "-R", filepath.Join(repo, path), dest); copy.Status != 0 {
			t.Fatalf("copy %s: %s", path, copy.Stderr)
		}
	}
	conftest := os.Getenv("CI_TOOLS_CONFTEST")
	if conftest == "" {
		var err error
		conftest, err = exec.LookPath("conftest")
		if err != nil {
			t.Fatal("a prepared native Conftest must be on PATH or in CI_TOOLS_CONFTEST")
		}
	}
	parsed := wfParse(t, conftest, repo, "yaml", ".github/ci-tools.yaml")
	var manifest map[string]any
	if err := json.Unmarshal(parsed, &manifest); err != nil {
		t.Fatal(err)
	}
	qrow, erow, crow, jrow := wfModelRows(wfMachine(t))
	rows := map[string]map[string]any{}
	for _, raw := range manifest["tools"].([]any) {
		row := raw.(map[string]any)
		rows[row["name"].(string)] = row
	}
	version := func(row string) string { return rows[row]["version"].(string) }
	assets := filepath.Join(f.root, "assets")
	if err := os.MkdirAll(assets, 0o700); err != nil {
		t.Fatal(err)
	}
	quint := filepath.Join(assets, qrow)
	armWrite(t, quint, []byte("#!/bin/sh\nprintf '%s\\n' '"+version(qrow)+"'\n"), 0o755)
	evaluator := filepath.Join(assets, erow+".tar.gz")
	armArchive(t, evaluator, armArchiveMember{name: "quint_evaluator", data: []byte("#!/bin/sh\nprintf 'fixture evaluator\\n'\n"), mode: 0o755})
	jre := filepath.Join(assets, jrow+".tar.gz")
	armArchive(t, jre, armArchiveMember{name: "jdk-fixture-jre/bin/java", data: []byte("#!/bin/sh\nprintf 'openjdk version \"" + version(jrow) + "\"\\n' >&2\n"), mode: 0o755})
	apalache := filepath.Join(assets, "apalache.tar.gz")
	armArchive(t, apalache,
		armArchiveMember{name: "apalache/bin/apalache-mc", data: []byte("#!/bin/sh\nprintf '%s\\n' '" + version("apalache") + "'\n"), mode: 0o755},
		armArchiveMember{name: "apalache/lib/apalache.jar", data: []byte("fixture jar\n"), mode: 0o644})
	prerequisite := filepath.Join(assets, crow+".tar.gz")
	armArchive(t, prerequisite, armArchiveMember{name: "conftest", source: conftest, mode: 0o755})
	routes := map[string]string{}
	routeRows := map[string]string{}
	f.tree = &PayloadTree{Directory: assets}
	for name, path := range map[string]string{qrow: quint, erow: evaluator, jrow: jre, "apalache": apalache, crow: prerequisite} {
		digest, err := wfSHA256(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Link(path, filepath.Join(assets, "sha256:"+digest)); err != nil {
			t.Fatal(err)
		}
		rows[name]["digest"], rows[name]["max_time"] = digest, 2
		address, err := url.Parse(rows[name]["primary"].(string))
		if err != nil || address.Host != "github.com" {
			t.Fatalf("fixture row %s has no GitHub primary", name)
		}
		routes["/github"+address.Path] = path
		routeRows["/github"+address.Path] = name
		encoded, err := json.Marshal(rows[name])
		if err != nil {
			t.Fatal(err)
		}
		var row PayloadRow
		if err := json.Unmarshal(encoded, &row); err != nil {
			t.Fatal(err)
		}
		f.tree.Rows = append(f.tree.Rows, row)
	}
	if err := wfWriteJSON(filepath.Join(f.root, ".github/ci-tools.yaml"), manifest); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests[routeRows[r.URL.Path]]++
		f.mu.Unlock()
		path, exists := routes[r.URL.Path]
		if !exists {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, path)
	}))
	t.Cleanup(server.Close)
	f.bin = filepath.Join(f.root, "bin")
	for _, dir := range []string{f.bin, filepath.Join(f.root, "home"), filepath.Join(f.root, "tmp")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	f.realCurl, err = wfRealCurl(filepath.Join(wfDir(), "bin"))
	if err != nil {
		t.Fatal(err)
	}
	mkdir, err := exec.LookPath("mkdir")
	if err != nil {
		t.Fatal(err)
	}
	mv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatal(err)
	}
	// The second writer is stopped immediately after its cold fast-path check, at the
	// standard parent mkdir both installers execute. This changes scheduling, not the
	// installer. A final-move barrier lets the reader see removal before replacement.
	armWrite(t, filepath.Join(f.bin, "mkdir"), []byte("#!/bin/sh\nif [ \"${ARM_SECOND:-}\" = yes ] && [ \"$#\" = 3 ] && [ \"$1\" = -p ] && [ \"$2\" = -- ] && [ \"$3\" = \"$ARM_PARENT\" ] && [ ! -e \"$ARM_ONCE\" ]; then\n  : > \"$ARM_ONCE\"\n  printf 'checked\\n' >&3\n  IFS= read -r release <&4 || exit 90\nfi\nexec '"+mkdir+"' \"$@\"\n"), 0o755)
	armWrite(t, filepath.Join(f.bin, "mv"), []byte("#!/bin/sh\nlast=''\nfor arg in \"$@\"; do last=$arg; done\nif [ \"${ARM_SECOND:-}\" = yes ] && [ \"$last\" = \"$ARM_DEST\" ]; then\n  printf 'publishing\\n' >&3\n  IFS= read -r release <&4 || exit 91\nfi\nexec '"+mv+"' \"$@\"\n"), 0o755)
	armWrite(t, filepath.Join(f.bin, "curl"), []byte("#!/bin/sh\nif [ \"${ARM_HOLD_FETCH:-}\" = yes ]; then\n  for arg in \"$@\"; do\n    if [ \"$arg\" = \"$ARM_QUINT_URL\" ]; then\n      printf 'fetch\\n' >&3\n      IFS= read -r release <&4 || exit 92\n    fi\n  done\nfi\nexec '"+f.realCurl+"' \"$@\"\n"), 0o755)
	f.env = []string{"PATH=" + f.bin + ":" + os.Getenv("PATH"), "HOME=" + filepath.Join(f.root, "home"), "TMPDIR=" + filepath.Join(f.root, "tmp"), "RUNNER_TEMP=" + filepath.Join(f.root, "tmp"), "LC_ALL=C", "CI_TOOLS_CONFTEST=", "CI_TOOLS_MANIFEST=" + filepath.Join(f.root, ".github/ci-tools.yaml"), "CI_TOOLS_GITHUB_BASE=" + server.URL + "/github", "CI_TOOLS_GHCR_BASE=" + server.URL + "/ghcr", "CI_TOOLS_URL_BASE=" + server.URL + "/url", "CI_TOOLS_NPM_BASE=" + server.URL + "/npm", "http_proxy=http://127.0.0.1:1", "https_proxy=http://127.0.0.1:1", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "no_proxy=127.0.0.1", "NO_PROXY=127.0.0.1", "ARM_QUINT_URL=" + server.URL + "/github" + strings.TrimPrefix(rows[qrow]["primary"].(string), "https://github.com")}
	return f
}

type armTreeObject struct {
	path   string
	info   os.FileInfo
	digest string
}

func armTreeSnapshot(t *testing.T, layout wfModelLayout) []armTreeObject {
	t.Helper()
	var objects []armTreeObject
	for _, root := range layout.Paths {
		if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			object := armTreeObject{path: path, info: info}
			if info.Mode().IsRegular() {
				object.digest, err = wfSHA256(path)
			}
			objects = append(objects, object)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return objects
}

func armTreeStable(objects []armTreeObject, checkDigest bool) error {
	for _, object := range objects {
		info, err := os.Stat(object.path)
		if err != nil {
			return fmt.Errorf("consumer window: returned path %s disappeared: %w", object.path, err)
		}
		before, after := object.info.Sys().(*syscall.Stat_t), info.Sys().(*syscall.Stat_t)
		if !os.SameFile(object.info, info) || object.info.Mode() != info.Mode() {
			return fmt.Errorf("consumer window: returned object %s was replaced (device/inode %d/%d -> %d/%d)", object.path, before.Dev, before.Ino, after.Dev, after.Ino)
		}
		if object.info.Size() != info.Size() || !object.info.ModTime().Equal(info.ModTime()) || before.Ctim != after.Ctim {
			return fmt.Errorf("consumer window: returned object %s changed metadata", object.path)
		}
		if checkDigest && info.Mode().IsRegular() {
			digest, err := wfSHA256(object.path)
			if err != nil || digest != object.digest {
				return fmt.Errorf("consumer window: returned file %s changed bytes: %v", object.path, err)
			}
		}
	}
	return nil
}

// TestModelConcurrentPublication uses two real public consumers. The second has already
// observed the cold destination when its parent-mkdir barrier holds it. The first completes
// and its returned tree is read before the second is released, throughout that consumer's
// execution, and after it exits. A remove/move writer is caught before its final move, while
// the first reader is active, even if the eventual replacement has byte-identical files.
func TestModelConcurrentPublication(t *testing.T) {
	if err := wfCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("CASE") != "" {
		r := wfBegin(t)
		if r.id != "concurrent" {
			t.Fatalf("unknown concurrent-publication case %q", r.id)
		}
	}
	t.Run("stand-in-curl", func(t *testing.T) {
		temp := t.TempDir()
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		binaryDir := filepath.Join(temp, "binary")
		if err := os.MkdirAll(binaryDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(self, filepath.Join(binaryDir, "curl")); err != nil {
			t.Fatal(err)
		}
		stand := filepath.Join(temp, "ci-tools-proof/bin")
		called := filepath.Join(temp, "stand-in-called")
		armWrite(t, filepath.Join(stand, "curl"), []byte("#!/bin/sh\nprintf 'stand-in\\n' >> '"+called+"'\nexit 94\n"), 0o755)
		t.Setenv("RUNNER_TEMP", temp)
		t.Setenv("PATH", stand+":"+binaryDir+":"+os.Getenv("PATH"))
		f := armPublicationPrepare(t)
		var mu sync.Mutex
		count := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			count++
			mu.Unlock()
			fmt.Fprint(w, "real curl response\n")
		}))
		defer server.Close()
		result := procRun(t, procSpec{Args: []string{filepath.Join(f.bin, "curl"), "-q", "--noproxy", "*", server.URL}, Env: f.env, Dir: f.root, Timeout: 10 * time.Second})
		mu.Lock()
		requests := count
		mu.Unlock()
		if result.Status != 0 || string(result.Stdout) != "real curl response\n" || requests != 1 {
			t.Fatalf("fixture curl exit=%d stdout=%q requests=%d stderr=%s", result.Status, result.Stdout, requests, result.Stderr)
		}
		if _, err := os.Lstat(called); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the fixture ran the workflow stand-in: %v", err)
		}
		t.Logf("fixture selected %s past both stand-ins; real curl made %d request", f.realCurl, requests)
	})
	f := armPublicationPrepare(t)
	for _, tc := range []struct {
		name                         string
		firstJava, secondJava, stale bool
	}{
		{"cold", false, false, false},
		{"java-non-java", true, false, false},
		{"non-java-java", false, true, false},
		{"stale-incomplete", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "shared tools")
			first := wfModelFootprint(t, f.tree, wfMachine(t), dir, tc.firstJava)
			second := wfModelFootprint(t, f.tree, wfMachine(t), dir, tc.secondJava)
			f.mu.Lock()
			before := maps.Clone(f.requests)
			f.mu.Unlock()
			if tc.stale {
				armWrite(t, first.Quint, []byte("stale executable\n"), 0o755)
				armWrite(t, filepath.Join(filepath.Dir(first.Quint), ".ci-tools-"+first.Rows[0]), []byte(strings.Repeat("0", 64)+"\n"), 0o644)
				// A matching marker is not a complete evaluator or Apalache tree.
				for _, index := range []int{1, 3} {
					armWrite(t, filepath.Join(first.Paths[index], ".ci-tools-"+first.Rows[index]), []byte(wfPayloadRow(t, f.tree, first.Rows[index]).Digest+"\n"), 0o644)
				}
				armWrite(t, filepath.Join(first.Apalache, "bin/apalache-mc"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			eventsR, eventsW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer eventsR.Close()
			defer eventsW.Close()
			releaseR, releaseW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer releaseR.Close()
			defer releaseW.Close()
			args := []string{"tools"}
			if tc.secondJava {
				args = append(args, "--java")
			}
			cmd := exec.CommandContext(ctx, f.models, args...)
			cmd.Dir = f.root
			cmd.Env = append(append([]string{}, f.env...), "MODELS_TOOLS_DIR="+dir, "ARM_SECOND=yes", "ARM_PARENT="+dir, "ARM_DEST="+filepath.Dir(first.Quint), "ARM_ONCE="+filepath.Join(filepath.Dir(dir), "barrier-once"))
			cmd.ExtraFiles = []*os.File{eventsW, releaseR}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			eventsW.Close()
			releaseR.Close()
			group := cmd.Process.Pid
			defer syscall.Kill(-group, syscall.SIGKILL)
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			events := make(chan string, 4)
			go func() {
				defer close(events)
				scanner := bufio.NewScanner(eventsR)
				for scanner.Scan() {
					events <- scanner.Text()
				}
			}()
			select {
			case event := <-events:
				if event != "checked" {
					t.Fatalf("second consumer's barrier: %q", event)
				}
			case err := <-done:
				t.Fatalf("second consumer exited before cold check: %v; %s", err, stderr.Bytes())
			case <-ctx.Done():
				t.Fatal("second consumer never reached its cold-check barrier")
			}
			firstArgs := []string{f.models, "tools"}
			if tc.firstJava {
				firstArgs = append(firstArgs, "--java")
			}
			result := procRun(t, procSpec{Args: firstArgs, Dir: f.root, Env: append(append([]string{}, f.env...), "MODELS_TOOLS_DIR="+dir), Timeout: 30 * time.Second})
			if result.Status != 0 || string(result.Stdout) != first.Assignments {
				t.Fatalf("first consumer exit=%d stdout=%q expected=%q stderr=%s", result.Status, result.Stdout, first.Assignments, result.Stderr)
			}
			if err := first.check(t, f.tree, f.root); err != nil {
				t.Fatal(err)
			}
			objects := armTreeSnapshot(t, first)
			if err := armTreeStable(objects, true); err != nil {
				t.Fatal(err)
			}
			if _, err := releaseW.Write([]byte("release\n")); err != nil {
				t.Fatal(err)
			}
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			var windowErr error
			var waited error
		reading:
			for {
				select {
				case event, open := <-events:
					if !open {
						events = nil
						continue
					}
					if event != "publishing" {
						t.Errorf("unexpected consumer event %q", event)
					}
					if err := armTreeStable(objects, true); err != nil {
						if windowErr == nil {
							windowErr = err
						}
						t.Logf("caught while second writer is held before its final rename: %v", err)
					}
					if _, err := releaseW.Write([]byte("release\n")); err != nil {
						t.Fatal(err)
					}
				case <-ticker.C:
					if err := armTreeStable(objects, false); err != nil && windowErr == nil {
						windowErr = err
					}
				case waited = <-done:
					break reading
				case <-ctx.Done():
					t.Fatal("second consumer did not finish inside its bound")
				}
			}
			if windowErr != nil {
				t.Error(windowErr)
			}
			if err := armTreeStable(objects, true); err != nil {
				t.Error(err)
			}
			if waited != nil || stdout.String() != second.Assignments {
				t.Errorf("second consumer err=%v stdout=%q expected=%q stderr=%s", waited, stdout.String(), second.Assignments, stderr.String())
			}
			if err := second.check(t, f.tree, f.root); err != nil {
				t.Error(err)
			}
			_, _, prerequisiteRow, _ := wfModelRows(wfMachine(t))
			for _, object := range second.objects(t, f.tree, wfMachine(t), ".github/actions/install-model-tools", filepath.Join(dir, ".prerequisites")) {
				path, err := object.Path(nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := wfPinnedDigest(f.tree, wfPayloadRow(t, f.tree, object.Row), path, object.Member); err != nil {
					t.Errorf("installed fixture member: %v", err)
				}
			}
			f.mu.Lock()
			for _, row := range f.tree.Rows {
				count := f.requests[row.Name] - before[row.Name]
				if row.Name == prerequisiteRow {
					if count == 0 {
						t.Error("neither public consumer fetched its cold, verified prerequisite archive")
					}
					continue
				}
				expected := 0
				for _, name := range first.Rows {
					if name == row.Name {
						expected = 1
					}
				}
				for _, name := range second.Rows {
					if name == row.Name {
						expected = 1
					}
				}
				if count != expected {
					t.Errorf("%s was fetched %d times, want %d; the waiting writer must reuse the published footprint", row.Name, count, expected)
				}
			}
			f.mu.Unlock()
			if !t.Failed() {
				t.Logf("two public consumers returned ordered assignments; %d first-reader objects retained device/inode, mode and bytes throughout the second consumer", len(objects))
			}
			if second.JRE != "" {
				t.Run("jar-footprint", func(t *testing.T) {
					jar := filepath.Join(second.Apalache, "lib/apalache.jar")
					for _, fault := range []string{"symlink", "directory"} {
						t.Run(fault, func(t *testing.T) {
							saved := jar + ".saved"
							if err := os.Rename(jar, saved); err != nil {
								t.Fatal(err)
							}
							t.Cleanup(func() {
								if err := os.Remove(jar); err != nil {
									t.Error(err)
								}
								if err := os.Rename(saved, jar); err != nil {
									t.Error(err)
								}
							})
							if fault == "symlink" {
								if err := os.Symlink(saved, jar); err != nil {
									t.Fatal(err)
								}
							} else if err := os.Mkdir(jar, 0o644); err != nil {
								t.Fatal(err)
							}
							if err := second.check(t, f.tree, f.root); err == nil || !strings.Contains(err.Error(), "Apalache jar") {
								t.Fatalf("accepted %s in place of the jar: %v", fault, err)
							} else {
								t.Log(err)
							}
						})
					}
				})
			}
		})
	}
	t.Run("failed-owner-cleanup", func(t *testing.T) { armFailedOwner(t, f) })
	t.Run("dead-owner-refused", func(t *testing.T) { armDeadOwner(t, f) })
}

func armFailedOwner(t *testing.T, f *armPublicationFixture) {
	dir := filepath.Join(t.TempDir(), "tools")
	layout := wfModelFootprint(t, f.tree, wfMachine(t), dir, false)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	eventsR, eventsW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer eventsR.Close()
	defer eventsW.Close()
	releaseR, releaseW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer releaseR.Close()
	defer releaseW.Close()
	cmd := exec.CommandContext(ctx, f.models, "tools")
	cmd.Dir = f.root
	cmd.Env = append(append([]string{}, f.env...), "MODELS_TOOLS_DIR="+dir, "ARM_HOLD_FETCH=yes")
	cmd.ExtraFiles = []*os.File{eventsW, releaseR}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	eventsW.Close()
	releaseR.Close()
	defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(eventsR)
		if scanner.Scan() {
			ready <- scanner.Text()
		}
	}()
	select {
	case event := <-ready:
		if event != "fetch" {
			t.Fatalf("owner barrier: %q", event)
		}
	case err := <-done:
		t.Fatalf("owner exited before fetch: %v %s", err, stderr.Bytes())
	case <-ctx.Done():
		t.Fatal("owner did not start its real fetch")
	}
	lock := filepath.Dir(layout.Quint) + ".lock"
	data, err := os.ReadFile(filepath.Join(lock, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid owner PID %q", data)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if _, err := releaseW.Write([]byte("release\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || stdout.Len() != 0 {
			t.Errorf("signalled owner succeeded: %s", stdout.Bytes())
		}
	case <-ctx.Done():
		t.Fatal("signalled owner did not exit")
	}
	if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owner %d left publication lock %s: %v", pid, lock, err)
	}
	if _, err := os.Stat(layout.Quint); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("signalled owner published Quint: %v", err)
	}
	result := procRun(t, procSpec{Args: []string{f.models, "tools"}, Dir: f.root, Env: append(append([]string{}, f.env...), "MODELS_TOOLS_DIR="+dir), Timeout: 30 * time.Second})
	if result.Status != 0 || string(result.Stdout) != layout.Assignments {
		t.Fatalf("next owner could not install after signal cleanup: exit=%d stdout=%q stderr=%s", result.Status, result.Stdout, result.Stderr)
	}
	t.Logf("TERM ended owner %d; its trap removed %s, and the next public consumer installed successfully", pid, lock)
}

func armDeadOwner(t *testing.T, f *armPublicationFixture) {
	dir := filepath.Join(t.TempDir(), "tools")
	layout := wfModelFootprint(t, f.tree, wfMachine(t), dir, false)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	owner := exec.CommandContext(ctx, "true")
	owner.Dir = f.root
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	pid := owner.Process.Pid
	if err := owner.Wait(); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Dir(layout.Quint) + ".lock"
	armWrite(t, filepath.Join(lock, "pid"), []byte(strconv.Itoa(pid)+"\n"), 0o644)
	info, err := os.Stat(lock)
	if err != nil {
		t.Fatal(err)
	}
	result := procRun(t, procSpec{Args: []string{f.models, "tools"}, Dir: f.root, Env: append(append([]string{}, f.env...), "MODELS_TOOLS_DIR="+dir), Timeout: 20 * time.Second})
	if result.Status != 1 || len(result.Stdout) != 0 || !bytes.Contains(result.Stderr, []byte("stale publication lock "+lock+" belongs to dead PID "+strconv.Itoa(pid))) {
		t.Fatalf("dead lock not clearly refused: exit=%d stdout=%q stderr=%s", result.Status, result.Stdout, result.Stderr)
	}
	after, err := os.Stat(lock)
	data, readErr := os.ReadFile(filepath.Join(lock, "pid"))
	if err != nil || !os.SameFile(info, after) || readErr != nil || string(data) != strconv.Itoa(pid)+"\n" {
		t.Fatalf("dead-owner lock was stolen or changed: %v %v %q", err, readErr, data)
	}
	if _, err := os.Lstat(filepath.Dir(layout.Quint)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dead-owner refusal installed a tree: %v", err)
	}
	t.Logf("refused dead owner %d with lock path %s; retained its exact lock and PID", pid, lock)
}
