//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReviewNestedReplayCleanReapsOnlyRegisteredServers(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(strconv.FormatBool(failed), func(t *testing.T) {
			f := newFixture(t)
			nested := filepath.Join(f.root, "replay")
			f.git("worktree", "add", "--quiet", "--detach", nested, f.head)
			nestedOutput := filepath.Join(f.root, "replay-output")
			query := rawQuery
			want := 0
			var environment []string
			if failed {
				query += " || query_status=$?"
				want = 17
				environment = []string{"CI_RETIRE_FIXTURE_MODE=fail-after-server", "CI_RETIRE_FIXTURE_QUERY_STATUS=17"}
			}
			body := "cd " + shellQuote(nested) + "\n" +
				"CI_RETIRE_FIXTURE_OUTPUT=" + shellQuote(nestedOutput) + " " + query + "\n" +
				"CI_RETIRE_FIXTURE_OUTPUT=" + shellQuote(nestedOutput) + " \"$CI_RETIRE\" bazel -- clean --expunge\n" +
				"exit ${query_status:-0}\n"
			status, out := f.run("inventory", body, environment...)
			if status != want {
				t.Fatalf("registered replay cleanup status %d want %d: %s", status, want, out)
			}
			if _, err := os.Lstat(nestedOutput); !os.IsNotExist(err) {
				t.Fatalf("replay clean retained actual output: %v", err)
			}
			f.retired()
			for _, call := range f.calls() {
				if call.Directory == f.workspace {
					t.Fatalf("nested replay invented outer Bazel work: %+v", call)
				}
			}
		})
	}
}

func TestFailedNestedQueryWithoutServerStartsNoProbe(t *testing.T) {
	f := newFixture(t)
	nested := filepath.Join(f.root, "replay")
	f.git("worktree", "add", "--quiet", "--detach", nested, f.head)
	status, out := f.run("inventory", "cd "+shellQuote(nested)+"\n"+rawQuery,
		"CI_RETIRE_FIXTURE_QUERY_STATUS=17")
	if status != 17 {
		t.Fatalf("no-server failure lost original status: %d: %s", status, out)
	}
	if !strings.Contains(out, "no server ownership captured") {
		t.Fatalf("no-match bookkeeping was not distinguished from ownership proof: %s", out)
	}
	f.retired()
	calls := f.calls()
	if len(calls) != 1 || calls[0].Directory != nested || strings.Join(calls[0].Args, " ") != "query //..." {
		t.Fatalf("failed query invented info or cleanup calls: %+v", calls)
	}
}

func TestFailedNestedRegistrationDiscardsSuppliedServerProof(t *testing.T) {
	f := newFixture(t)
	nested := filepath.Join(f.root, "replay")
	f.git("worktree", "add", "--quiet", "--detach", nested, f.head)
	parent := lifetime{
		Repository: f.repository,
		Scratch:    f.scratch,
		Workspace:  f.workspace,
		Head:       f.head,
		Bazel:      f.raw,
		Protected:  paths{f.repository, f.protected, f.selected, f.complete},
	}
	self, err := readProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	candidate := parent
	candidate.Workspace = nested
	candidate.Server = self.processIdentity
	candidate.ServerArgs = "--workspace_directory=" + nested + "\x00--output_base=" + f.output + "\x00"
	candidate.Roots, err = recordPaths(f.repository, f.scratch, nested, filepath.Join(nested, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	registration := registeredServer{
		Lifetime: candidate,
		Nested:   true,
		Failed:   true,
		Deadline: time.Now().Add(sessionWait),
	}
	body, err := json.Marshal(registration)
	if err != nil {
		t.Fatal(err)
	}
	processing := filepath.Join(f.root, "failed.processing")
	if err := os.WriteFile(processing, body, 0600); err != nil {
		t.Fatal(err)
	}
	var validated lifetime
	if err := finishRegistration(processing, func(received *registeredServer) error {
		err := validateRegisteredServer(&parent, received)
		validated = received.Lifetime
		return err
	}); err != nil {
		t.Fatalf("failed query without a matching server was refused: %v", err)
	}
	if validated.Server != (processIdentity{}) || validated.ServerArgs != "" {
		t.Errorf("no-match retained client-supplied reaping proof: %+v, argv %q", validated.Server, validated.ServerArgs)
	}
	ack, err := os.ReadFile(filepath.Join(f.root, "failed.ack"))
	if err != nil {
		t.Fatal(err)
	}
	if string(ack) != "no-server-proof" {
		t.Errorf("failed no-match registration authorized a server: %q", ack)
	}
	if calls := f.calls(); len(calls) != 0 {
		t.Fatalf("failed registration started a Bazel probe: %+v", calls)
	}
}

func TestAdoptedServerDiscoveryRejectsEmptyLiveArgv(t *testing.T) {
	for _, empty := range []bool{false, true} {
		name := "ordinary-no-match"
		if empty {
			name = "empty-argv"
		}
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("/bin/cat")
			if empty {
				cmd.Args = []string{""}
			}
			stdout, output, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				stdout.Close()
				output.Close()
			})
			cmd.Stdout = output
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				stdin.Close()
				t.Fatal(err)
			}
			output.Close()
			t.Cleanup(func() {
				stdin.Close()
				cmd.Process.Kill()
				cmd.Wait()
			})
			if err := stdout.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := stdin.Write([]byte{'r'}); err != nil {
				t.Fatal(err)
			}
			var acknowledged [1]byte
			if _, err := io.ReadFull(stdout, acknowledged[:]); err != nil {
				t.Fatalf("cat did not acknowledge readiness: %v", err)
			}
			if acknowledged[0] != 'r' {
				t.Fatalf("cat readiness acknowledgment = %q, want %q", acknowledged[:], "r")
			}
			before, err := readProcess(cmd.Process.Pid)
			if err != nil || before.exited() || before.Parent != os.Getpid() {
				t.Fatalf("fixture is not a live direct child: %+v (%v)", before, err)
			}
			argv, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "cmdline"))
			if err != nil {
				t.Fatal(err)
			}
			if empty && !bytes.Equal(argv, []byte{0}) {
				t.Fatalf("fixture argv = %q, want exactly one NUL byte", argv)
			}
			state := lifetime{Workspace: t.TempDir()}
			discoveryErr := state.discoverAdoptedServer()
			after, err := readProcess(cmd.Process.Pid)
			if err != nil || after.exited() || after.processIdentity != before.processIdentity {
				t.Fatalf("fixture changed during discovery: %+v => %+v (%v)", before, after, err)
			}
			if empty && discoveryErr == nil {
				t.Error("live child with empty argv was accepted as a no-match")
			}
			if !empty && discoveryErr != nil {
				t.Errorf("ordinary nonmatching child was refused: %v", discoveryErr)
			}
			if state.Server != (processIdentity{}) || state.ServerArgs != "" {
				t.Errorf("nonmatching child authorized server reaping: %+v, argv %q", state.Server, state.ServerArgs)
			}
		})
	}
}

func TestRegistrationPublisherWaitsForClaimedValidation(t *testing.T) {
	for _, mode := range []string{"timely", "late", "late-accepted", "publication-error", "timely-publication-error", "cancellation-error", "cancellation-inspection-error"} {
		t.Run(mode, func(t *testing.T) {
			directory := t.TempDir()
			deadline := time.Now().Add(200 * time.Millisecond)
			timely := mode == "timely" || mode == "timely-publication-error"
			if timely {
				deadline = time.Now().Add(sessionWait)
			}
			published := make(chan error, 1)
			go func() { published <- publishRegistration(directory, registeredServer{Deadline: deadline}) }()
			processing := ""
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for processing == "" {
				entries, err := os.ReadDir(directory)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.HasSuffix(entry.Name(), ".ready") {
						ready := filepath.Join(directory, entry.Name())
						processing = strings.TrimSuffix(ready, ".ready") + ".processing"
						if err := os.Rename(ready, processing); err != nil {
							t.Fatal(err)
						}
						break
					}
				}
				if time.Now().After(deadline) {
					t.Fatal("validator did not claim request before deadline")
				}
				if processing == "" {
					<-ticker.C
				}
			}
			fifo := filepath.Join(directory, "held-read")
			if err := syscall.Mkfifo(fifo, 0600); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() {
				if mode == "late-accepted" {
					_, err := os.ReadFile(fifo)
					if err == nil {
						err = publishRegistrationResult(strings.TrimSuffix(processing, ".processing")+".ack", []byte("accepted"))
					}
					os.Remove(processing)
					finished <- err
					return
				}
				finished <- finishRegistration(processing, func(*registeredServer) error {
					_, err := os.ReadFile(fifo)
					return err
				})
			}()
			writer, err := os.OpenFile(fifo, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			var restrictedDirectory *os.File
			if mode == "cancellation-error" {
				name := strings.TrimSuffix(processing, ".processing")
				if err := os.Mkdir(name+".cancelled", 0700); err != nil {
					writer.Close()
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(name+".cancelled", "held"), nil, 0600); err != nil {
					writer.Close()
					t.Fatal(err)
				}
				if err := os.WriteFile(name+".ready", []byte("claimed request"), 0600); err != nil {
					writer.Close()
					t.Fatal(err)
				}
			}
			if mode == "cancellation-inspection-error" {
				restrictedDirectory, err = os.Open(directory)
				if err != nil {
					writer.Close()
					t.Fatal(err)
				}
				t.Cleanup(func() {
					restrictedDirectory.Chmod(0700)
					restrictedDirectory.Close()
				})
				if err := restrictedDirectory.Chmod(0000); err != nil {
					writer.Close()
					t.Fatal(err)
				}
				name := strings.TrimSuffix(processing, ".processing")
				for _, suffix := range []string{".ack", ".ready", ".processing"} {
					_, err := os.Lstat(name + suffix)
					if !errors.Is(err, syscall.EACCES) {
						writer.Close()
						t.Fatalf("registry inspection did not fail with EACCES: %v", err)
					}
				}
			}
			if (mode == "cancellation-error" || mode == "cancellation-inspection-error") && !time.Now().Before(deadline) {
				if restrictedDirectory != nil {
					restrictedDirectory.Chmod(0700)
				}
				writer.Close()
				<-finished
				t.Fatal("cancellation fixture was not ready before its deadline")
			}
			if !timely {
				timer := time.NewTimer(time.Until(deadline))
				<-timer.C
				select {
				case err := <-published:
					if restrictedDirectory != nil {
						if err := restrictedDirectory.Chmod(0700); err != nil {
							writer.Close()
							t.Fatal(err)
						}
					}
					writer.Close()
					<-finished
					t.Fatalf("publisher returned while validation still reads: %v", err)
				case <-time.After(20 * time.Millisecond):
				}
			}
			if mode == "cancellation-error" {
				name := strings.TrimSuffix(processing, ".processing")
				if err := os.Remove(filepath.Join(name+".cancelled", "held")); err != nil {
					writer.Close()
					t.Fatal(err)
				}
				if err := os.Remove(name + ".cancelled"); err != nil {
					writer.Close()
					t.Fatal(err)
				}
				select {
				case err := <-published:
					writer.Close()
					<-finished
					t.Fatalf("replacement ready cancellation released original validation: %v", err)
				case <-time.After(20 * time.Millisecond):
				}
			}
			if restrictedDirectory != nil {
				if err := restrictedDirectory.Chmod(0700); err != nil {
					writer.Close()
					t.Fatal(err)
				}
			}
			if mode == "publication-error" || mode == "timely-publication-error" {
				if err := os.Mkdir(strings.TrimSuffix(processing, ".processing")+".ack", 0700); err != nil {
					t.Fatal(err)
				}
			}
			writer.Close()
			validationErr := <-finished
			if mode == "timely-publication-error" {
				var publicationErr *os.LinkError
				ack := strings.TrimSuffix(processing, ".processing") + ".ack"
				if !errors.As(validationErr, &publicationErr) || publicationErr.Op != "rename" || publicationErr.New != ack {
					t.Fatalf("terminal publication did not fail at the ACK rename: %v", validationErr)
				}
			}
			select {
			case err := <-published:
				if mode == "timely-publication-error" && !time.Now().Before(deadline) {
					t.Fatalf("timely fixture exceeded its acceptance deadline: validation %v, publisher %v", validationErr, err)
				}
				if mode == "timely" && err != nil {
					t.Fatalf("timely validation refused: %v", err)
				}
				if mode != "timely" && err == nil {
					t.Fatal("late or unpublished validation accepted")
				}
				if (mode == "publication-error" || mode == "timely-publication-error") && validationErr == nil {
					t.Fatal("lost terminal publication error")
				}
			case <-time.After(time.Second):
				t.Fatal("publisher did not observe terminal validation")
			}
		})
	}
	t.Run("unclaimed", func(t *testing.T) {
		directory := t.TempDir()
		err := publishRegistration(directory, registeredServer{Deadline: time.Now().Add(40 * time.Millisecond)})
		if err == nil {
			t.Fatal("unclaimed registration succeeded")
		}
		entries, readErr := os.ReadDir(directory)
		if readErr != nil || len(entries) != 0 {
			t.Fatalf("unclaimed cancellation left registry entries: %+v (%v)", entries, readErr)
		}
	})
}

func TestServerRegistrationFailurePreventsRetirement(t *testing.T) {
	for _, request := range []string{"invalid", `{"Deadline":"2000-01-01T00:00:00Z"}`} {
		t.Run(request, func(t *testing.T) {
			f := newFixture(t)
			body := "printf '%s' " + shellQuote(request) + ` > "$LEGION_RETIRE_STATE.servers/rejected.ready"
while [ ! -f "$LEGION_RETIRE_STATE.servers/rejected.ack" ]; do :; done
`
			f.refused(f.run("inventory", body))
		})
	}
}

func TestReviewMissingOriginalRawStartIsFrozen(t *testing.T) {
	f := newFixture(t)
	backup := f.raw + ".saved"
	body := "mv -- " + shellQuote(f.raw) + " " + shellQuote(backup) + "\n" + rawQuery + " || :\nmv -- " + shellQuote(backup) + " " + shellQuote(f.raw) + "\n" + rawQuery
	f.refused(f.run("inventory", body))
}

func TestReviewRawAndBatchPreserveOriginal17OnStateFailure(t *testing.T) {
	for _, kind := range []string{"inventory", "selector"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			f.output = filepath.Join(f.scratch, "base-output")
			body := rawQuery
			if kind == "selector" {
				body = `"$CI_RETIRE" batch -- "$LEGION_INVENTORY_BAZEL" --batch "--output_base=$CI_RETIRE_FIXTURE_OUTPUT" query //...`
			}
			status, out := f.run(kind, body, "CI_RETIRE_FIXTURE_MODE=state-write-failure", "CI_RETIRE_FIXTURE_QUERY_STATUS=17", "CI_RETIRE_FIXTURE_OUTPUT="+f.output)
			if status != 17 {
				t.Fatalf("%s replaced original17 with %d: %s", kind, status, out)
			}
			if !strings.Contains(out, "ci-retire:") {
				t.Fatalf("state failure had no diagnostic: %s", out)
			}
		})
	}
}

func TestReviewProtectedComponentsAndIntermediateLinks(t *testing.T) {
	for _, mode := range []string{"component-dotdot", "intermediate-link", "directory-dotdot", "link-directory-dotdot", "outside-directory-dotdot", "alternate-dotdot", "outside-alternate-dotdot"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			var reader string
			alternate, object := "", ""
			if mode == "alternate-dotdot" || mode == "outside-alternate-dotdot" {
				objects := filepath.Join(f.root, "objects")
				if err := os.MkdirAll(filepath.Join(objects, "info"), 0700); err != nil {
					t.Fatal(err)
				}
				hash := exec.Command("git", "hash-object", "-w", filepath.Join(f.protected, "reader"))
				hash.Dir = f.repository
				hash.Env = append(append([]string{}, f.env...), "GIT_OBJECT_DIRECTORY="+objects)
				output, err := hash.CombinedOutput()
				if err != nil {
					t.Fatalf("write alternate Git object: %v: %s", err, output)
				}
				object = strings.TrimSpace(string(output))
				parent := f.scratch
				if mode == "outside-alternate-dotdot" {
					parent = filepath.Join(f.root, "outside")
					if err := os.Mkdir(parent, 0700); err != nil {
						t.Fatal(err)
					}
				}
				alternate = parent + "/../objects"
				reader = alternate + "/" + object[:2] + "/" + object[2:]
				f.write(filepath.Join(f.repository, ".git", "objects", "info", "alternates"), objects+"\n"+alternate+"\n")
				if got := f.git("cat-file", "blob", object); got != "protected" {
					t.Fatalf("Git did not read the alternate object: %q", got)
				}
			} else if mode == "component-dotdot" {
				child := filepath.Join(f.scratch, "child")
				if err := os.Mkdir(child, 0700); err != nil {
					t.Fatal(err)
				}
				f.write(filepath.Join(f.scratch, "reader"), "protected component bytes\n")
				link := filepath.Join(f.root, "outside-link")
				if err := os.Symlink(child, link); err != nil {
					t.Fatal(err)
				}
				reader = link + "/../reader"
			} else if mode == "intermediate-link" {
				link := filepath.Join(f.scratch, "reader-link")
				if err := os.Symlink(f.protected, link); err != nil {
					t.Fatal(err)
				}
				outer := filepath.Join(f.root, "outside-link")
				if err := os.Symlink(link, outer); err != nil {
					t.Fatal(err)
				}
				reader = outer + "/reader"
			} else {
				parent := f.scratch
				if mode == "outside-directory-dotdot" {
					parent = filepath.Join(f.root, "outside")
					if err := os.Mkdir(parent, 0700); err != nil {
						t.Fatal(err)
					}
				}
				child := filepath.Join(parent, "sub")
				if err := os.Mkdir(child, 0700); err != nil {
					t.Fatal(err)
				}
				reader = child + "/../../protected/reader"
				if mode == "link-directory-dotdot" {
					alias := filepath.Join(f.root, "reader-alias")
					if err := os.Symlink(reader, alias); err != nil {
						t.Fatal(err)
					}
					reader = alias
				}
			}
			readReader := func() ([]byte, error) {
				data, err := os.ReadFile(reader)
				if alternate == "" || err != nil {
					return data, err
				}
				cmd := exec.Command("git", "cat-file", "blob", object)
				cmd.Dir = f.repository
				cmd.Env = append(append([]string{}, f.env...), "GIT_OBJECT_DIRECTORY="+alternate)
				return cmd.CombinedOutput()
			}
			before, err := readReader()
			if err != nil {
				t.Fatal(err)
			}
			if alternate != "" && string(before) != "protected\n" {
				t.Fatalf("original alternate reader returned %q", before)
			}
			var status int
			var out string
			if alternate == "" {
				status, out = f.run("inventory", ":", "GOROOT="+reader)
			} else {
				status, out = f.run("inventory", ":")
			}
			if mode == "outside-directory-dotdot" || mode == "outside-alternate-dotdot" {
				if status != 0 {
					t.Fatalf("outside-only protected traversal refused: %s", out)
				}
				f.retired()
			} else {
				f.refused(status, out)
			}
			after, err := readReader()
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("protected reader changed: %q => %q (%v)", before, after, err)
			}
		})
	}
}

func TestReviewCancellationDuringInitializationStartsNoWork(t *testing.T) {
	for _, incoming := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(strconv.Itoa(int(incoming)), func(t *testing.T) {
			f := newFixture(t)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(f.root, "git-bin")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			git := filepath.Join(bin, "git")
			f.write(git, "#!/bin/sh\nCI_RETIRE_FIXTURE_ROLE=initial-git exec "+shellQuote(exe)+" \"$@\"\n")
			if err := os.Chmod(git, 0700); err != nil {
				t.Fatal(err)
			}
			workMarker := filepath.Join(f.root, "work-started")
			cmd := f.command("inventory", "printf started > "+shellQuote(workMarker), "PATH="+bin+":"+os.Getenv("PATH"))
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			pid := waitPID(t, filepath.Join(f.root, "initial-git.pid"))
			if err := cmd.Process.Signal(incoming); err != nil {
				t.Fatal(err)
			}
			waitReviewCommand(t, cmd, &out, 128+int(incoming))
			if _, err := os.Lstat(workMarker); !os.IsNotExist(err) {
				t.Fatalf("work started after initialization cancellation: %v: %s", err, out.String())
			}
			if _, _, state := fixtureStat(pid); state != "" && state != "Z" {
				t.Fatalf("initial metadata client still alive: %d %s", pid, state)
			}
		})
	}
}

func TestReviewSignalBeforeTerminalSetupFailure(t *testing.T) {
	f := newFixture(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	procDir := filepath.Join(f.root, "proc")
	if err := os.Mkdir(procDir, 0700); err != nil {
		t.Fatal(err)
	}
	workMarker := filepath.Join(f.root, "work-started")
	cmd := f.command("inventory", "printf started > "+shellQuote(workMarker), "CI_RETIRE_FIXTURE_ROLE=settle-cli", "CI_RETIRE_SETTLE_PROC="+procDir)
	cmd.Path, cmd.Args[0] = exe, exe
	cmd.Args = append(cmd.Args[:2:2], append([]string{"--" + strings.Repeat("invalid", 2048)}, cmd.Args[2:]...)...)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, writer.Fd(), syscall.F_SETPIPE_SZ, 4096); errno != 0 {
		t.Fatal(errno)
	}
	var out bytes.Buffer
	cmd.Stderr = writer
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reader.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var first [1]byte
	if _, err := io.ReadFull(reader, first[:]); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitSignalDelivered(t, filepath.Join(procDir, "signal-delivered"))
	if err := reader.SetReadDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	out.Write(first[:])
	if _, err := io.Copy(&out, reader); err != nil {
		t.Fatal(err)
	}
	waitReviewCommand(t, cmd, &out, 143)
	if !strings.Contains(out.String(), "flag provided but not defined") {
		t.Fatalf("missing terminal flag diagnostic: %s", out.String())
	}
	if _, err := os.Stat(workMarker); !os.IsNotExist(err) {
		t.Fatalf("terminal setup launched work: %v", err)
	}
}

func TestReviewDeferredFailurePreservesWork17(t *testing.T) {
	t.Run("probe", func(t *testing.T) {
		f := newFixture(t)
		bin := filepath.Join(f.root, "git-bin")
		if err := os.Mkdir(bin, 0700); err != nil {
			t.Fatal(err)
		}
		git := filepath.Join(bin, "git")
		f.write(git, "#!/bin/sh\nexit 23\n")
		if err := os.Chmod(git, 0700); err != nil {
			t.Fatal(err)
		}
		status, out := f.run("inventory", "exit 17", "PATH="+bin+":"+os.Getenv("PATH"))
		if status != 17 || !strings.Contains(out, "failed with status 23") {
			t.Fatalf("deferred probe returned %d: %s", status, out)
		}
		f.refused(status, out)
	})
	t.Run("registry", func(t *testing.T) {
		f := newFixture(t)
		body := `printf invalid > "$LEGION_RETIRE_STATE.servers/rejected.ready"
deadline=$((SECONDS+3))
while [ ! -f "$LEGION_RETIRE_STATE.servers/rejected.ack" ]; do
  if (( SECONDS >= deadline )); then exit 86; fi
done
exit 17`
		status, out := f.run("inventory", body)
		if status != 17 || !strings.Contains(out, "cleanup refused or failed") {
			t.Fatalf("deferred registry failure returned %d: %s", status, out)
		}
		f.refused(status, out)
	})
}

func TestReviewCleanupFailureBeforeSettlementSignal(t *testing.T) {
	for _, test := range []struct {
		name    string
		status  int
		timeout bool
	}{
		{"exit19", 19, false},
		{"timeout124", 124, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			procDir := filepath.Join(f.root, "proc")
			fifoDir := filepath.Join(procDir, "999999")
			if err := os.MkdirAll(fifoDir, 0700); err != nil {
				t.Fatal(err)
			}
			fifo := filepath.Join(fifoDir, "stat")
			if err := syscall.Mkfifo(fifo, 0600); err != nil {
				t.Fatal(err)
			}
			env := []string{"CI_RETIRE_FIXTURE_ROLE=settle-cli", "CI_RETIRE_SETTLE_PROC=" + procDir, "CI_RETIRE_FIXTURE_CLEAN_SETTLE=" + procDir, "CI_RETIRE_FIXTURE_CLEAN_STATUS=19"}
			bound := 5 * time.Second
			if test.timeout {
				env = append(env, "CI_RETIRE_FIXTURE_CLEAN_TIMEOUT=1")
				bound = expungeCommandWait + 3*time.Second
			}
			cmd := f.command("inventory", rawQuery, env...)
			cmd.Path, cmd.Args[0] = exe, exe
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			cliPID := waitPID(t, filepath.Join(procDir, "cli.pid"))
			writer := openReviewFIFOWriter(t, fifo, bound)
			cleanupPID := waitPID(t, filepath.Join(f.root, "bazel.pid"))
			if _, _, state := fixtureStat(cleanupPID); state != "" {
				t.Fatalf("cleanup was not reaped before settlement signal: %d %s", cleanupPID, state)
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			waitSignalDelivered(t, filepath.Join(procDir, "signal-delivered"))
			if err := os.WriteFile(filepath.Join(procDir, strconv.Itoa(cliPID), "task", "1", "children"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.WriteString("999999 (done) Z 1 1 1 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1\n"); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			waitReviewCommand(t, cmd, &out, test.status)
			if !strings.Contains(out.String(), "failed with status "+strconv.Itoa(test.status)) {
				t.Fatalf("missing command-local cleanup status: %s", out.String())
			}
			for _, path := range []string{f.workspace, f.scratch, f.output} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("failed cleanup removed %s: %v", path, err)
				}
			}
		})
	}
}

func TestReviewCancellationDuringSettlementIsNotLost(t *testing.T) {
	for _, test := range []struct {
		name     string
		incoming syscall.Signal
		work     int
		want     int
		refusal  bool
	}{
		{"INT-work0", syscall.SIGINT, 0, 130, false},
		{"TERM-work0", syscall.SIGTERM, 0, 143, false},
		{"TERM-work17", syscall.SIGTERM, 17, 17, false},
		{"TERM-stored-refusal-work0", syscall.SIGTERM, 0, 143, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			procDir := filepath.Join(f.root, "proc")
			fifoDir := filepath.Join(procDir, "999999")
			if err := os.MkdirAll(fifoDir, 0700); err != nil {
				t.Fatal(err)
			}
			fifo := filepath.Join(fifoDir, "stat")
			if err := syscall.Mkfifo(fifo, 0600); err != nil {
				t.Fatal(err)
			}
			workPIDPath := filepath.Join(f.root, "work.pid")
			body := "printf '%s\\n' \"$$\" > " + shellQuote(workPIDPath) + "\n" +
				"cli_pid=$(cat " + shellQuote(filepath.Join(procDir, "cli.pid")) + ")\nprintf '999999\\n' > " + shellQuote(procDir) + "/\"$cli_pid\"/task/1/children\n" +
				"exit " + strconv.Itoa(test.work)
			if test.refusal {
				f.git("worktree", "lock", f.workspace)
			}
			cmd := f.command("inventory", body, "CI_RETIRE_FIXTURE_ROLE=settle-cli", "CI_RETIRE_SETTLE_PROC="+procDir)
			cmd.Path, cmd.Args[0] = exe, exe
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					cmd.Process.Kill()
					cmd.Wait()
				}
			})
			cliPID := waitPID(t, filepath.Join(procDir, "cli.pid"))
			writer := openReviewFIFOWriter(t, fifo, 5*time.Second)
			workPID := waitPID(t, workPIDPath)
			if _, _, state := fixtureStat(workPID); state != "" {
				t.Fatalf("work was not reaped before settlement signal: %d %s", workPID, state)
			}
			if err := cmd.Process.Signal(test.incoming); err != nil {
				t.Fatal(err)
			}
			waitSignalDelivered(t, filepath.Join(procDir, "signal-delivered"))
			if err := os.WriteFile(filepath.Join(procDir, strconv.Itoa(cliPID), "task", "1", "children"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.WriteString("999999 (done) Z 1 1 1 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1\n"); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			waitReviewCommand(t, cmd, &out, test.want)
			if test.refusal {
				if !strings.Contains(out.String(), "locked or prunable") {
					t.Fatalf("missing stored refusal diagnostic: %s", out.String())
				}
				f.refused(test.want, out.String())
			} else {
				f.retired()
			}
		})
	}
}

func TestReviewCancellationDuringCleanupPreservesWorkStatus(t *testing.T) {
	for _, test := range []struct {
		name    string
		work    int
		cleanup int
		want    int
	}{
		{"work17", 17, 0, 17},
		{"work0", 0, 0, 143},
		{"work17-cleanup19", 17, 19, 17},
		{"work0-cleanup19", 0, 19, 143},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			procDir := filepath.Join(f.root, "proc")
			if err := os.Mkdir(procDir, 0700); err != nil {
				t.Fatal(err)
			}
			fifo := filepath.Join(f.root, "cleanup-release")
			if err := syscall.Mkfifo(fifo, 0600); err != nil {
				t.Fatal(err)
			}
			workPIDPath := filepath.Join(f.root, "work.pid")
			body := rawQuery + "\nprintf '%s\\n' \"$$\" > " + shellQuote(workPIDPath) + "\nexit " + strconv.Itoa(test.work)
			cmd := f.command("inventory", body, "CI_RETIRE_FIXTURE_ROLE=settle-cli", "CI_RETIRE_SETTLE_PROC="+procDir, "CI_RETIRE_FIXTURE_CLEAN_FIFO="+fifo)
			if test.cleanup != 0 {
				cmd.Env = append(cmd.Env, "CI_RETIRE_FIXTURE_CLEAN_STATUS="+strconv.Itoa(test.cleanup))
			}
			cmd.Path, cmd.Args[0] = exe, exe
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					cmd.Process.Kill()
					cmd.Wait()
				}
			})
			writer := openReviewFIFOWriter(t, fifo, 5*time.Second)
			t.Cleanup(func() { _, _ = writer.Write([]byte{'r'}) })
			workPID := waitPID(t, workPIDPath)
			if _, _, state := fixtureStat(workPID); state != "" {
				t.Fatalf("work was not reaped before cleanup signal: %d %s", workPID, state)
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			waitSignalDelivered(t, filepath.Join(procDir, "signal-delivered"))
			for _, path := range []string{f.workspace, f.scratch, f.output} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("cleanup removed %s before release: %v", path, err)
				}
			}
			if _, err := writer.Write([]byte{'r'}); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			waitReviewCommand(t, cmd, &out, test.want)
			if test.cleanup == 0 {
				f.retired()
			} else {
				if !strings.Contains(out.String(), "failed with status 19") {
					t.Fatalf("missing command-local cleanup status: %s", out.String())
				}
				if _, err := os.Stat(f.workspace); err != nil {
					t.Fatal("failed expunge removed source", err)
				}
				if _, err := os.Stat(f.output); err != nil {
					t.Fatal("failed expunge removed output", err)
				}
			}
		})
	}
}

func openReviewFIFOWriter(t *testing.T, path string, limit time.Duration) *os.File {
	t.Helper()
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if err == nil {
			writer := os.NewFile(uintptr(fd), path)
			t.Cleanup(func() { writer.Close() })
			return writer
		}
		if !errors.Is(err, syscall.ENXIO) {
			t.Fatal(err)
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("fixture did not open phase FIFO: %s", path)
		}
	}
}

func waitSignalDelivered(t *testing.T, path string) {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("test process did not observe the delivered signal")
		}
	}
}

func TestReviewProcessWalkHandlesESRCHAndContinuesPastUncertainMember(t *testing.T) {
	if !processGone(syscall.ESRCH) || !processGone(os.ErrNotExist) {
		t.Fatal("processGone must treat both ESRCH and ENOENT as disappeared")
	}
	if processGone(syscall.EACCES) {
		t.Fatal("processGone must keep EACCES as uncertainty")
	}
	procDir := t.TempDir()
	selfDir := filepath.Join(procDir, strconv.Itoa(os.Getpid()), "task", "1")
	if err := os.MkdirAll(selfDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(selfDir, "children"), []byte("101 102 103\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeStat := func(pid int, body string) {
		dir := filepath.Join(procDir, strconv.Itoa(pid))
		if err := os.MkdirAll(filepath.Join(dir, "task", "1"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "task", "1", "children"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeStat(101, "101 (first) S 1 101 777 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 11\n")
	writeStat(102, "102 (corrupt) bad\n")
	writeStat(103, "103 (second) S 1 103 777 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 22\n")
	members, _, err := sessionMembersAt(procDir, 777, time.Now().Add(time.Second))
	if err == nil {
		t.Fatal("expected uncertainty error for corrupt member stat")
	}
	found := make(map[int]bool)
	for _, m := range members {
		found[m.PID] = true
	}
	if !found[101] || !found[103] {
		t.Fatalf("walk stopped at first error instead of collecting remaining known members: %+v (%v)", members, err)
	}
	writeStat(104, "104 (unrelated) S 1 104 888 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 33\n")
	if err := os.WriteFile(filepath.Join(selfDir, "children"), []byte("101 104\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "104", "task", "1", "children"), []byte("103\n"), 0600); err != nil {
		t.Fatal(err)
	}
	members, _, err = sessionMembersAt(procDir, 777, time.Now().Add(time.Second))
	if err != nil {
		t.Fatalf("could not walk an owned descendant behind a different session: %v", err)
	}
	found = make(map[int]bool)
	for _, member := range members {
		found[member.PID] = true
	}
	if !found[101] || !found[103] || found[104] {
		t.Fatalf("lost owned descendants behind another session: %+v", members)
	}
}

func TestIncompleteProcessSnapshotNeedsTwoCleanWalks(t *testing.T) {
	root := t.TempDir()
	task := filepath.Join(root, strconv.Itoa(os.Getpid()), "task", "1")
	if err := os.MkdirAll(task, 0700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(task, "snapshot")
	for _, suffix := range []string{"0", "1", "2"} {
		if err := syscall.Mkfifo(fifo+suffix, 0600); err != nil {
			t.Fatal(err)
		}
	}
	children := filepath.Join(task, "children")
	if err := os.Symlink(fifo+"0", children); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	previous := sessionProcRoot
	sessionProcRoot = root
	t.Cleanup(func() { sessionProcRoot = previous })
	go func() { done <- settleSession(999999, nil) }()
	for i, snapshot := range []string{"0\n", "", ""} {
		writer, err := os.OpenFile(fifo+strconv.Itoa(i), os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			writer.Close()
			t.Fatalf("settled before two complete snapshots: %v", err)
		default:
		}
		if err := os.Remove(children); err != nil {
			writer.Close()
			t.Fatal(err)
		}
		if i < 2 {
			err = os.Symlink(fifo+strconv.Itoa(i+1), children)
		} else {
			err = os.WriteFile(children, nil, 0600)
		}
		if err != nil {
			writer.Close()
			t.Fatal(err)
		}
		if _, err := writer.WriteString(snapshot); err != nil {
			writer.Close()
			t.Fatal(err)
		}
		writer.Close()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("incomplete snapshot poisoned later complete walks: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("settlement did not finish after two complete snapshots")
	}
}

func waitReviewCommand(t *testing.T, cmd *exec.Cmd, out *bytes.Buffer, want int) {
	t.Helper()
	cmd.WaitDelay = time.Second
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	select {
	case <-done:
		if got := cmd.ProcessState.ExitCode(); got != want {
			t.Fatalf("status %d want %d: %s", got, want, out.String())
		}
	case <-deadline.C:
		cmd.Process.Kill()
		<-done
		t.Fatalf("review fixture did not settle: %s", out.String())
	}
}

func TestFirstFailureWaitBeforePublication(t *testing.T) {
	var outcome, local lifetimeResult
	stop := beginCancellation(&outcome)
	defer stop()
	cmd := exec.Command("bash", "-c", "exit 17")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go waitOwned(cmd, done, &local, &outcome)
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for outcome.load() == 0 {
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("Wait did not record work before publishing its result")
		}
	}
	activeCancellation.signals <- syscall.SIGTERM
	for cancellationStatus() == 0 {
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("signal receiver did not record cancellation")
		}
	}
	if got := outcome.load(); got != 17 {
		t.Fatalf("later signal replaced observed work17 with %d", got)
	}
	select {
	case <-done:
		if got := local.load(); got != 17 {
			t.Fatalf("command-local result = %d, want 17", got)
		}
	case <-deadline.C:
		t.Fatal("Wait did not publish its result")
	}
}

func TestFirstFailureClosureDrainsSignal(t *testing.T) {
	var outcome lifetimeResult
	c := &lifetimeCancellation{
		signals: make(chan os.Signal, 1),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
		result:  &outcome,
	}
	c.signals <- syscall.SIGTERM
	done := make(chan int, 1)
	go func() { done <- c.finish() }()
	<-c.stop
	c.receiveSignals()
	select {
	case got := <-done:
		if got != 143 || c.status.Load() != 143 {
			t.Fatalf("closed outcome = %d, forwarding = %d, want 143/143", got, c.status.Load())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("signal receiver did not close")
	}
}

func TestFirstFailureAdoptedRefusalBeforeSignal(t *testing.T) {
	state := lifetime{Refusal: "stored ownership refusal"}
	var outcome lifetimeResult
	outcome.recordError(state.verifyFinal(&lifetime{}))
	stop := beginCancellation(&outcome)
	activeCancellation.signals <- syscall.SIGTERM
	if got := stop(); got != 1 {
		t.Fatalf("later signal replaced adopted refusal with %d", got)
	}
}
