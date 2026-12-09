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
	"slices"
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
	flock, err := exec.LookPath("flock")
	if err != nil {
		t.Fatalf("util-linux flock, which the installer requires, is not on PATH: %v", err)
	}
	// A writer with ARM_PARENT is stopped immediately after its cold fast-path check, at the
	// standard parent mkdir every installer executes. This changes scheduling, not the
	// installer. A final-move barrier (ARM_DEST) lets the reader see removal before replacement,
	// and holds a child that is about to publish while its parent is killed.
	armWrite(t, filepath.Join(f.bin, "mkdir"), []byte("#!/bin/sh\nif [ -n \"${ARM_PARENT:-}\" ] && [ \"$#\" = 3 ] && [ \"$1\" = -p ] && [ \"$2\" = -- ] && [ \"$3\" = \"$ARM_PARENT\" ] && [ ! -e \"$ARM_ONCE\" ]; then\n  : > \"$ARM_ONCE\"\n  printf 'checked\\n' >&3\n  IFS= read -r release <&4 || exit 90\nfi\nexec '"+mkdir+"' \"$@\"\n"), 0o755)
	armWrite(t, filepath.Join(f.bin, "mv"), []byte("#!/bin/sh\nlast=''\nfor arg in \"$@\"; do last=$arg; done\nif [ -n \"${ARM_DEST:-}\" ] && [ \"$last\" = \"$ARM_DEST\" ]; then\n  printf 'publishing\\n' >&3\n  IFS= read -r release <&4 || exit 91\nfi\nexec '"+mv+"' \"$@\"\n"), 0o755)
	// Every flock call reaches the real util-linux flock. A writer with ARM_FLOCK_LOG records the
	// installer's arguments and the file its descriptor names; ARM_FLOCK_WAIT then replaces only
	// the wait, so the real flock reaches its timeout inside this case's bound.
	armWrite(t, filepath.Join(f.bin, "flock"), []byte("#!/bin/sh\nif [ -n \"${ARM_FLOCK_LOG:-}\" ]; then\n  fd=''\n  for arg in \"$@\"; do fd=$arg; done\n  { printf '%s\\n' \"$@\"; readlink \"/proc/$$/fd/$fd\"; } >> \"$ARM_FLOCK_LOG\"\nfi\nif [ -n \"${ARM_FLOCK_WAIT:-}\" ] && [ \"$1\" = -w ]; then\n  shift 2\n  exec '"+flock+"' -w \"$ARM_FLOCK_WAIT\" \"$@\"\nfi\nexec '"+flock+"' \"$@\"\n"), 0o755)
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
// The lifetime cases hold a writer inside the installer's flock lock and read, from /proc,
// which processes of its session hold the lock's descriptor: a second writer waits in the real
// flock, a cancelled command ends its installer's process group before it reports, a killed
// holder's surviving child and a killed command's surviving installer keep the waiter blocked,
// the next writer proceeds once every descriptor has closed, a writer refuses at its
// acquisition bound, and a lock path that is not a regular file is refused and left in place.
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
			cmd.Env = append(append([]string{}, f.env...), "MODELS_TOOLS_DIR="+dir, "ARM_PARENT="+dir, "ARM_DEST="+filepath.Dir(first.Quint), "ARM_ONCE="+filepath.Join(filepath.Dir(dir), "barrier-once"))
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
	t.Run("contended-acquisition", func(t *testing.T) { armContended(t, f) })
	t.Run("killed-holder-surviving-child", func(t *testing.T) { armKilledHolder(t, f) })
	t.Run("cancelled-cli", func(t *testing.T) { armCancelledConsumer(t, f) })
	t.Run("killed-cli-surviving-installer", func(t *testing.T) { armKilledConsumer(t, f) })
	t.Run("acquisition-bound", func(t *testing.T) { armAcquisitionBound(t, f) })
	t.Run("signal-cleanup", func(t *testing.T) { armSignalCleanup(t, f) })
	t.Run("conflicting-lock-object", func(t *testing.T) { armConflictingLock(t, f) })
}

// armWindow is how long a case watches a waiting writer stay blocked after it changes what
// holds the lock.
const armWindow = 300 * time.Millisecond

// armBarrier is the event and release pipes of one consumer's fixture barriers, its fd 3 and 4.
type armBarrier struct {
	eventsW, releaseR, releaseW *os.File
	events                      <-chan string
}

func armNewBarrier(t *testing.T) *armBarrier {
	t.Helper()
	eventsR, eventsW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	releaseR, releaseW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, file := range []*os.File{eventsR, eventsW, releaseR, releaseW} {
			file.Close()
		}
	})
	events := make(chan string, 4)
	go func() {
		defer close(events)
		scanner := bufio.NewScanner(eventsR)
		for scanner.Scan() {
			events <- scanner.Text()
		}
	}()
	return &armBarrier{eventsW: eventsW, releaseR: releaseR, releaseW: releaseW, events: events}
}

func (b *armBarrier) await(t *testing.T, ctx context.Context, c *armConsumer, want string) {
	t.Helper()
	select {
	case event := <-b.events:
		if event != want {
			t.Fatalf("barrier event %q, want %q", event, want)
		}
	case <-c.done:
		t.Fatalf("models tools exited before its %s barrier: %v; %s", want, c.err, c.output(t).stderr)
	case <-ctx.Done():
		t.Fatalf("models tools never reached its %s barrier", want)
	}
}

func (b *armBarrier) release(t *testing.T) {
	t.Helper()
	if _, err := b.releaseW.Write([]byte("release\n")); err != nil {
		t.Fatal(err)
	}
}

// armConsumer is one public models tools process a case reads while it runs, in a session of
// its own, which holds the process group the command runs each script in. Its streams go to
// files: a child that outlives the command can hold them open after the command exits.
type armConsumer struct {
	cmd            *exec.Cmd
	session        int
	stdout, stderr string
	done           chan struct{}
	err            error
}

type armOutput struct{ stdout, stderr []byte }

func armStart(t *testing.T, f *armPublicationFixture, dir string, env []string, barrier *armBarrier) *armConsumer {
	t.Helper()
	streams := t.TempDir()
	c := &armConsumer{stdout: filepath.Join(streams, "stdout"), stderr: filepath.Join(streams, "stderr"), done: make(chan struct{})}
	stdout, err := os.Create(c.stdout)
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	stderr, err := os.Create(c.stderr)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	c.cmd = exec.Command(f.models, "tools")
	c.cmd.Dir = f.root
	c.cmd.Env = append(append(append([]string{}, f.env...), "MODELS_TOOLS_DIR="+dir), env...)
	c.cmd.Stdout, c.cmd.Stderr = stdout, stderr
	if barrier != nil {
		c.cmd.ExtraFiles = []*os.File{barrier.eventsW, barrier.releaseR}
	}
	c.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if barrier != nil {
		barrier.eventsW.Close()
		barrier.releaseR.Close()
	}
	c.session = c.cmd.Process.Pid
	t.Cleanup(func() { armKillSession(t, c.session) })
	go func() {
		c.err = c.cmd.Wait()
		close(c.done)
	}()
	return c
}

func (c *armConsumer) running() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

func (c *armConsumer) output(t *testing.T) armOutput {
	t.Helper()
	stdout, err := os.ReadFile(c.stdout)
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := os.ReadFile(c.stderr)
	if err != nil {
		t.Fatal(err)
	}
	return armOutput{stdout: stdout, stderr: stderr}
}

func (c *armConsumer) wait(t *testing.T, ctx context.Context) armOutput {
	t.Helper()
	select {
	case <-c.done:
	case <-ctx.Done():
		t.Fatalf("models tools %d did not exit inside its bound; stderr: %s", c.session, c.output(t).stderr)
	}
	return c.output(t)
}

func (c *armConsumer) succeeds(t *testing.T, ctx context.Context, assignments string) {
	t.Helper()
	if out := c.wait(t, ctx); c.err != nil || string(out.stdout) != assignments {
		t.Fatalf("models tools %d: %v, stdout %q, want %q; stderr: %s", c.session, c.err, out.stdout, assignments, out.stderr)
	}
}

// fails requires the command to exit 1 with nothing on standard output and diagnostic on
// standard error, and returns its standard error.
func (c *armConsumer) fails(t *testing.T, ctx context.Context, diagnostic string) []byte {
	t.Helper()
	out := c.wait(t, ctx)
	var exit *exec.ExitError
	if !errors.As(c.err, &exit) || exit.ExitCode() != 1 || len(out.stdout) != 0 || !bytes.Contains(out.stderr, []byte(diagnostic)) {
		t.Fatalf("models tools %d: %v, stdout %q, want exit 1 with %q on stderr: %s", c.session, c.err, out.stdout, diagnostic, out.stderr)
	}
	return out.stderr
}

// armProcess is one live process as /proc shows it.
type armProcess struct {
	pid, ppid int
	comm      string
}

// armLockHolders lists the live processes of a session that hold an open descriptor of the lock
// file, or with a nil lock every live process of the session. A flock lock belongs to the open
// file description, so the kernel keeps it while any holder lives, whichever ran flock.
func armLockHolders(t *testing.T, session int, lock os.FileInfo) []armProcess {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var holders []armProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		proc := filepath.Join("/proc", entry.Name())
		stat, err := os.ReadFile(filepath.Join(proc, "stat"))
		left, right := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
		if err != nil || left < 0 || right < left {
			continue
		}
		// After the command name come the state, the parent, the process group and the session.
		fields := strings.Fields(string(stat[right+1:]))
		if len(fields) < 4 || fields[0] == "Z" || fields[3] != strconv.Itoa(session) {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1])
		process := armProcess{pid: pid, ppid: ppid, comm: string(stat[left+1 : right])}
		if lock == nil {
			holders = append(holders, process)
			continue
		}
		descriptors, err := os.ReadDir(filepath.Join(proc, "fd"))
		if err != nil {
			continue
		}
		for _, descriptor := range descriptors {
			if info, err := os.Stat(filepath.Join(proc, "fd", descriptor.Name())); err == nil && os.SameFile(info, lock) {
				holders = append(holders, process)
				break
			}
		}
	}
	return holders
}

// armKillSession sends SIGKILL to every live process of the session until none is left.
func armKillSession(t *testing.T, session int) {
	t.Helper()
	for range 100 {
		processes := armLockHolders(t, session, nil)
		if len(processes) == 0 {
			return
		}
		for _, process := range processes {
			_ = syscall.Kill(process.pid, syscall.SIGKILL)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("processes of session %d survived SIGKILL", session)
}

func armHolds(holders []armProcess, pid int) bool {
	return slices.ContainsFunc(holders, func(p armProcess) bool { return p.pid == pid })
}

// armTopHolder is the holder whose parent holds no descriptor of the lock: the installer
// subshell that opened the lock and ran flock. The other holders are its children.
func armTopHolder(t *testing.T, holders []armProcess) armProcess {
	t.Helper()
	var tops []armProcess
	for _, holder := range holders {
		if !armHolds(holders, holder.ppid) {
			tops = append(tops, holder)
		}
	}
	if len(tops) != 1 {
		t.Fatalf("lock holders %v have %d roots, want the one installer that took the lock", holders, len(tops))
	}
	return tops[0]
}

// armAwaitWaiter returns the flock process of c once it has waited armWindow on the lock another
// writer holds.
func armAwaitWaiter(t *testing.T, ctx context.Context, c *armConsumer, lock os.FileInfo, dest string) armProcess {
	t.Helper()
	for {
		for _, holder := range armLockHolders(t, c.session, lock) {
			if holder.comm == "flock" {
				time.Sleep(armWindow)
				armStillWaiting(t, c, holder, lock, dest)
				return holder
			}
		}
		select {
		case <-c.done:
			t.Fatalf("the second writer exited before it waited on the lock: %v; %s", c.err, c.output(t).stderr)
		case <-ctx.Done():
			t.Fatal("the second writer never waited on the lock")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// armStillWaiting requires the waiter to still block in flock, its writer to still run and
// nothing to be published at dest.
func armStillWaiting(t *testing.T, c *armConsumer, waiter armProcess, lock os.FileInfo, dest string) {
	t.Helper()
	if !c.running() {
		t.Fatalf("the waiting writer exited while the lock was held: %v; %s", c.err, c.output(t).stderr)
	}
	if !slices.Contains(armLockHolders(t, c.session, lock), waiter) {
		t.Fatalf("flock %d stopped waiting while the lock was held", waiter.pid)
	}
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s was published while another process held its lock: %v", dest, err)
	}
}

// armLockFile is the regular lock file at path.
func armLockFile(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("no regular publication lock file at %s: %v", path, err)
	}
	return info
}

// armSameLock requires the lock file at path to be the inode the case saw held: no writer
// removed or replaced it, and the case removed nothing by hand.
func armSameLock(t *testing.T, path string, lock os.FileInfo) {
	t.Helper()
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() || !os.SameFile(info, lock) {
		t.Fatalf("the publication lock %s was removed or replaced: %v", path, err)
	}
}

func (f *armPublicationFixture) fetched() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.requests)
}

// armFetched requires each row's origin requests since before to number want's count.
func armFetched(t *testing.T, f *armPublicationFixture, before, want map[string]int) {
	t.Helper()
	now := f.fetched()
	for row, count := range want {
		if got := now[row] - before[row]; got != count {
			t.Errorf("%s was fetched %d times, want %d", row, got, count)
		}
	}
}

// armLockCase is one lifetime case: a cold tools directory, its footprint and Quint's lock.
type armLockCase struct {
	ctx              context.Context
	dir, quint, lock string
	layout           wfModelLayout
	before           map[string]int
	qrow, erow       string
}

func armNewCase(t *testing.T, f *armPublicationFixture) *armLockCase {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	c := &armLockCase{ctx: ctx, dir: filepath.Join(t.TempDir(), "tools"), before: f.fetched()}
	c.layout = wfModelFootprint(t, f.tree, wfMachine(t), c.dir, false)
	c.quint = filepath.Dir(c.layout.Quint)
	c.lock = c.quint + ".lock"
	c.qrow, c.erow, _, _ = wfModelRows(wfMachine(t))
	return c
}

// installed requires the complete footprint, Quint fetched quintFetches times and the evaluator
// once, the same lock file and no process of session still holding it.
func (c *armLockCase) installed(t *testing.T, f *armPublicationFixture, lock os.FileInfo, session, quintFetches int) {
	t.Helper()
	if err := c.layout.check(t, f.tree, f.root); err != nil {
		t.Error(err)
	}
	armFetched(t, f, c.before, map[string]int{c.qrow: quintFetches, c.erow: 1})
	armSameLock(t, c.lock, lock)
	if holders := armLockHolders(t, session, lock); len(holders) != 0 {
		t.Errorf("processes %v of the first writer still hold %s", holders, c.lock)
	}
}

// armContended: the second writer passes its cold check and waits in the real flock while the
// first holds the lock inside its fetch. Once the first publishes and its descriptors close, the
// second acquires, rechecks under the lock and reuses the first writer's tree.
func armContended(t *testing.T, f *armPublicationFixture) {
	c := armNewCase(t, f)
	hold := armNewBarrier(t)
	first := armStart(t, f, c.dir, []string{"ARM_HOLD_FETCH=yes"}, hold)
	hold.await(t, c.ctx, first, "fetch")
	lock := armLockFile(t, c.lock)
	holder := armTopHolder(t, armLockHolders(t, first.session, lock))
	second := armStart(t, f, c.dir, nil, nil)
	waiter := armAwaitWaiter(t, c.ctx, second, lock, c.quint)
	hold.release(t)
	first.succeeds(t, c.ctx, c.layout.Assignments)
	objects := armTreeSnapshot(t, c.layout)
	second.succeeds(t, c.ctx, c.layout.Assignments)
	if err := armTreeStable(objects, true); err != nil {
		t.Error(err)
	}
	c.installed(t, f, lock, first.session, 1)
	if !t.Failed() {
		t.Logf("flock %d of the second writer waited on %s while installer %d held it inside its fetch; the second then reused all %d objects of the first writer's tree", waiter.pid, c.lock, holder.pid, len(objects))
	}
}

// armKilledHolder: SIGKILL ends the installer that holds the lock while its child, the final
// move, is held before it publishes. The public command exits, but the child keeps the lock's
// descriptor, so the waiting writer stays blocked and publishes nothing. Once the child has
// published and exited, the kernel releases the lock and the waiter reuses the child's tree.
func armKilledHolder(t *testing.T, f *armPublicationFixture) {
	c := armNewCase(t, f)
	hold := armNewBarrier(t)
	first := armStart(t, f, c.dir, []string{"ARM_DEST=" + c.quint}, hold)
	hold.await(t, c.ctx, first, "publishing")
	lock := armLockFile(t, c.lock)
	holder := armTopHolder(t, armLockHolders(t, first.session, lock))
	var child armProcess
	for _, process := range armLockHolders(t, first.session, nil) {
		if process.ppid == holder.pid && process.comm == "mv" {
			child = process
		}
	}
	if child.pid == 0 {
		t.Fatalf("installer %d holds %s with no final move held under it", holder.pid, c.lock)
	}
	second := armStart(t, f, c.dir, nil, nil)
	waiter := armAwaitWaiter(t, c.ctx, second, lock, c.quint)
	if err := syscall.Kill(holder.pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	first.fails(t, c.ctx, "models: model tools installer exited 137")
	time.Sleep(armWindow)
	armStillWaiting(t, second, waiter, lock, c.quint)
	if left := armLockHolders(t, first.session, lock); armHolds(left, holder.pid) || !armHolds(left, child.pid) {
		t.Fatalf("after its installer's death %s is held by %v, want child %d", c.lock, left, child.pid)
	}
	hold.release(t)
	second.succeeds(t, c.ctx, c.layout.Assignments)
	c.installed(t, f, lock, first.session, 1)
	if !t.Failed() {
		t.Logf("SIGKILL ended installer %d holding %s; its public command exited 1 while child %d (%s) still held the descriptor, and flock %d published nothing; after that child's final move ended, the waiter reused the tree it published", holder.pid, c.lock, child.pid, child.comm, waiter.pid)
	}
}

// armCancelledConsumer: SIGTERM cancels the public command whose installer holds the lock
// inside its fetch while a second writer waits. The command sends the installer's process
// group SIGTERM and reports the interruption only once that group has ended: when it exits, no
// process it started is left, the installer's trap has removed its staging directory, and the
// lock is free, so the waiting writer installs every row under the same lock file.
func armCancelledConsumer(t *testing.T, f *armPublicationFixture) {
	c := armNewCase(t, f)
	hold := armNewBarrier(t)
	first := armStart(t, f, c.dir, []string{"ARM_HOLD_FETCH=yes"}, hold)
	hold.await(t, c.ctx, first, "fetch")
	lock := armLockFile(t, c.lock)
	holders := armLockHolders(t, first.session, lock)
	stages, err := filepath.Glob(filepath.Join(c.dir, "."+c.qrow+".*"))
	if err != nil || len(stages) != 1 {
		t.Fatalf("the holder's staging directories: %v %v", stages, err)
	}
	second := armStart(t, f, c.dir, nil, nil)
	waiter := armAwaitWaiter(t, c.ctx, second, lock, c.quint)
	if err := syscall.Kill(first.cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	first.fails(t, c.ctx, "models: interrupted")
	if left := armLockHolders(t, first.session, nil); len(left) != 0 {
		t.Fatalf("processes %v of the cancelled command outlived its report", left)
	}
	if _, err := os.Lstat(stages[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the cancelled installer's trap left staging directory %s: %v", stages[0], err)
	}
	second.succeeds(t, c.ctx, c.layout.Assignments)
	c.installed(t, f, lock, first.session, 1)
	if !t.Failed() {
		t.Logf("SIGTERM cancelled the public command; when it reported the interruption none of %v, which held %s, was left and its trap had removed %s; the writer of flock %d then installed every row under the same lock file", holders, c.lock, stages[0], waiter.pid)
	}
}

// armKilledConsumer: SIGKILL ends the public command alone while its installer holds the lock
// inside its fetch. A dead command signals nothing, so the installer and its fetch outlive it
// and keep the lock's descriptor, and the waiting writer stays blocked. When every holder has
// died, the kernel releases the lock with their descriptors, and the waiter installs every row
// under the same lock file, nothing removed by hand.
func armKilledConsumer(t *testing.T, f *armPublicationFixture) {
	c := armNewCase(t, f)
	hold := armNewBarrier(t)
	first := armStart(t, f, c.dir, []string{"ARM_HOLD_FETCH=yes"}, hold)
	hold.await(t, c.ctx, first, "fetch")
	lock := armLockFile(t, c.lock)
	second := armStart(t, f, c.dir, nil, nil)
	waiter := armAwaitWaiter(t, c.ctx, second, lock, c.quint)
	if err := syscall.Kill(first.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	first.wait(t, c.ctx)
	var exit *exec.ExitError
	if !errors.As(first.err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("the public command did not end by SIGKILL: %v", first.err)
	}
	left := armLockHolders(t, first.session, lock)
	if len(left) == 0 {
		t.Fatalf("%s was released when the killed command died, while its installer could still publish", c.lock)
	}
	time.Sleep(armWindow)
	armStillWaiting(t, second, waiter, lock, c.quint)
	armKillSession(t, first.session)
	second.succeeds(t, c.ctx, c.layout.Assignments)
	c.installed(t, f, lock, first.session, 1)
	if !t.Failed() {
		t.Logf("SIGKILL ended the public command alone while %v still held %s and flock %d waited; once they died the waiter installed every row under the same lock file", left, c.lock, waiter.pid)
	}
}

// armAcquisitionBound: a writer that cannot take the lock within its bound refuses with the
// lock's path and publishes nothing, and the holder still completes. The installer asks flock
// for 300 seconds, as the stand-in's record shows; the stand-in shortens only that wait, so the
// real flock times out after one second.
func armAcquisitionBound(t *testing.T, f *armPublicationFixture) {
	c := armNewCase(t, f)
	hold := armNewBarrier(t)
	first := armStart(t, f, c.dir, []string{"ARM_HOLD_FETCH=yes"}, hold)
	hold.await(t, c.ctx, first, "fetch")
	lock := armLockFile(t, c.lock)
	record := filepath.Join(t.TempDir(), "flock.args")
	started := time.Now()
	second := armStart(t, f, c.dir, []string{"ARM_FLOCK_WAIT=1", "ARM_FLOCK_LOG=" + record}, nil)
	stderr := second.fails(t, c.ctx, "timed out after 300 seconds waiting for publication lock "+c.lock)
	waited := time.Since(started)
	if !bytes.Contains(stderr, []byte("models: model tools installer exited 1\n")) {
		t.Errorf("the timed-out installer's status is not the command's diagnostic: %s", stderr)
	}
	data, err := os.ReadFile(record)
	args := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if err != nil || len(args) < 3 || args[0] != "-w" || args[1] != "300" || args[len(args)-1] != c.lock {
		t.Fatalf("the installer's flock call was %q (%v), want a 300-second wait on a descriptor of %s", args, err, c.lock)
	}
	if waited < time.Second {
		t.Fatalf("the second writer refused after %s, before flock's wait ended", waited)
	}
	if _, err := os.Lstat(c.quint); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the timed-out writer published %s: %v", c.quint, err)
	}
	if len(armLockHolders(t, first.session, lock)) == 0 {
		t.Fatal("the first writer lost the lock while the second timed out")
	}
	hold.release(t)
	first.succeeds(t, c.ctx, c.layout.Assignments)
	c.installed(t, f, lock, first.session, 1)
	if !t.Failed() {
		t.Logf("flock %q timed out after %s; the writer refused with exit 1 and published nothing, and the holder then installed", args, waited.Round(time.Millisecond))
	}
}

// armSignalCleanup: TERM ends the installer that holds the lock inside its fetch. Its trap
// removes the staging directory and leaves the lock file in place; the kernel releases the lock
// with its descriptors, and the next public consumer installs under the same lock file.
func armSignalCleanup(t *testing.T, f *armPublicationFixture) {
	c := armNewCase(t, f)
	hold := armNewBarrier(t)
	first := armStart(t, f, c.dir, []string{"ARM_HOLD_FETCH=yes"}, hold)
	hold.await(t, c.ctx, first, "fetch")
	lock := armLockFile(t, c.lock)
	holder := armTopHolder(t, armLockHolders(t, first.session, lock))
	stages, err := filepath.Glob(filepath.Join(c.dir, "."+c.qrow+".*"))
	if err != nil || len(stages) != 1 {
		t.Fatalf("the holder's staging directories: %v %v", stages, err)
	}
	if err := syscall.Kill(holder.pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	hold.release(t)
	first.fails(t, c.ctx, "models: model tools installer exited 143")
	if holders := armLockHolders(t, first.session, lock); len(holders) != 0 {
		t.Fatalf("processes %v still hold %s after the signalled installer exited", holders, c.lock)
	}
	armSameLock(t, c.lock, lock)
	if _, err := os.Lstat(stages[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the TERM trap left staging directory %s: %v", stages[0], err)
	}
	if _, err := os.Lstat(c.quint); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the signalled installer published %s: %v", c.quint, err)
	}
	result := procRun(t, procSpec{Args: []string{f.models, "tools"}, Dir: f.root, Env: append(append([]string{}, f.env...), "MODELS_TOOLS_DIR="+c.dir), Timeout: 30 * time.Second})
	if result.Status != 0 || string(result.Stdout) != c.layout.Assignments {
		t.Fatalf("the next consumer could not install after the signal: exit=%d stdout=%q stderr=%s", result.Status, result.Stdout, result.Stderr)
	}
	// The signalled writer's fetch was released and completed before its trap ran, so the next
	// consumer fetched Quint a second time.
	c.installed(t, f, lock, first.session, 2)
	if !t.Failed() {
		t.Logf("TERM ended installer %d; its trap removed %s, the lock file %s stayed in place, and the next public consumer installed under it", holder.pid, stages[0], c.lock)
	}
}

// armConflictingLock: a lock path that is not a regular file, the old protocol's lock directory
// with its owner record among them, is refused before it is opened and left as it was, and
// nothing is installed.
func armConflictingLock(t *testing.T, f *armPublicationFixture) {
	for _, kind := range []string{"directory", "symlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			c := armNewCase(t, f)
			if err := os.MkdirAll(c.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "elsewhere")
			switch kind {
			case "directory":
				armWrite(t, filepath.Join(c.lock, "pid"), []byte("1\n"), 0o644)
			case "symlink":
				if err := os.Symlink(target, c.lock); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := syscall.Mkfifo(c.lock, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Lstat(c.lock)
			if err != nil {
				t.Fatal(err)
			}
			result := procRun(t, procSpec{Args: []string{f.models, "tools"}, Dir: f.root, Env: append(append([]string{}, f.env...), "MODELS_TOOLS_DIR="+c.dir), Timeout: 30 * time.Second})
			if result.TimedOut || result.Status != 1 || len(result.Stdout) != 0 || !bytes.Contains(result.Stderr, []byte("publication lock "+c.lock+" is not a regular file; it is left in place")) {
				t.Fatalf("the %s lock was not refused: exit=%d timed out=%v stdout=%q stderr=%s", kind, result.Status, result.TimedOut, result.Stdout, result.Stderr)
			}
			if after, err := os.Lstat(c.lock); err != nil || !os.SameFile(before, after) || after.Mode() != before.Mode() {
				t.Fatalf("the refused %s at %s was changed: %v", kind, c.lock, err)
			}
			if data, err := os.ReadFile(filepath.Join(c.lock, "pid")); kind == "directory" && (err != nil || string(data) != "1\n") {
				t.Fatalf("the old lock directory's owner record changed: %q %v", data, err)
			}
			if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the symlink's target was created: %v", err)
			}
			if _, err := os.Lstat(c.quint); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a tree was installed past the refused lock: %v", err)
			}
			armFetched(t, f, c.before, map[string]int{c.qrow: 0, c.erow: 0})
			t.Logf("refused the %s at %s before opening it and left it in place", kind, c.lock)
		})
	}
}
