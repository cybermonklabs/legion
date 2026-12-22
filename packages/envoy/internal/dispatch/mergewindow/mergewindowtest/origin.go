// Package mergewindowtest holds the merge window's real-git fixtures.
//
// A package whose tests make origins (NewOrigin, NewHarness) runs them through Main (or Run),
// under which the first test that makes one builds testdata/origin.sh's origin for the test
// binary, and each test copies it rather than running the script again; NewOrigin and Clone fail a
// test of a binary whose TestMain runs neither:
//
//	func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }
package mergewindowtest

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/testcheckout"
)

// Origin is the script's commit graph, served with partial-clone support, and the environment
// of the git commands the fixture runs on it. held is every commit the origin is known to hold:
// the named fixture commits, each commit Commit wrote into it and each one Push sent it. mu
// guards held, since subtests can share an Origin.
type Origin struct {
	root, home string
	shas       map[string]string
	mu         sync.Mutex
	held       map[string]bool
}

// NewOrigin gives the test an origin of its own: the fixture shared with the script-verdict
// generator, testdata/origin.sh's commit graph. It copies the server tree of the test binary's
// origin (requireTemplate) byte for byte into a directory of the test's and shares its named
// commits; buildTemplate packed the server's repository, so the copy is a few files.
// testdata/origin.sh clears every GIT_ variable it inherits and gives each git it runs no global or
// system configuration, so the caller's git settings reach none of it.
func NewOrigin(t testing.TB) *Origin {
	t.Helper()
	built := requireTemplate(t)
	o := &Origin{root: t.TempDir(), home: t.TempDir(), shas: built.shas}
	// The template's server holds no symbolic link: Serve makes each one, in the test's copy.
	if err := os.CopyFS(filepath.Join(o.root, "server"), os.DirFS(filepath.Join(built.dir, "server"))); err != nil {
		t.Fatalf("copy the template origin: %v", err)
	}
	o.held = make(map[string]bool, len(o.shas))
	for _, sha := range o.shas {
		o.held[sha] = true
	}
	return o
}

// NewOriginFormat is NewOrigin of the same commit graph in format, sha1 or sha256: a SHA-256
// origin, whose commits are 64 hex digits, is built afresh by testdata/origin.sh for the test, and
// a SHA-1 one is NewOrigin's.
func NewOriginFormat(t testing.TB, format string) *Origin {
	t.Helper()
	if format == "sha1" {
		return NewOrigin(t)
	}
	o := &Origin{root: t.TempDir(), home: t.TempDir()}
	shas, err := buildOriginFormat(o.root, format)
	if err != nil {
		t.Fatal(err)
	}
	o.shas = shas
	return o
}

// originScript is testdata/origin.sh's path, found from this file's own, as a test's runfiles
// hold it under Bazel (testcheckout.Runfile). It answers an error rather than failing a test, which
// requireTemplate does with the error.
func originScript() (string, error) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("find testdata/origin.sh: the Go runtime names no source file of this package")
	}
	return filepath.Join(filepath.Dir(testcheckout.Runfile(source)), "..", "testdata", "origin.sh"), nil
}

// buildOrigin runs testdata/origin.sh into dir, an empty directory it also runs in, and answers
// the 33 commits the script names, by name. Its error carries the script's output.
func buildOrigin(dir string) (map[string]string, error) {
	return buildOriginFormat(dir, "sha1")
}

// buildOriginFormat is buildOrigin of an origin whose objects are named in format.
func buildOriginFormat(dir, format string) (map[string]string, error) {
	script, err := originScript()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("bash", script, dir, format)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("build conflict origin: %v\n%s", err, out)
	}
	shas := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && commitid.Valid(fields[1]) {
			shas[fields[0]] = fields[1]
		}
	}
	if len(shas) != 33 {
		return nil, fmt.Errorf("origin returned %d named commits, want 33: %s", len(shas), out)
	}
	return shas, nil
}

// SHA is the commit testdata/origin.sh named name; it panics on a name the fixture lacks.
func (o *Origin) SHA(name string) string {
	sha, ok := o.shas[name]
	if !ok {
		panic("unknown origin commit: " + name)
	}
	return sha
}

// URL is the origin server root: repo o/r is URL()+"/o/r.git".
func (o *Origin) URL() string { return "file://" + filepath.Join(o.root, "server") }

// Serve makes the origin server answer repo, an owner/name of owner o, with o/r's repository, so
// a window of a second repository can ask the conflict worker about o/r's commits.
func (o *Origin) Serve(t testing.TB, repo string) {
	t.Helper()
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner != "o" {
		t.Fatalf("Serve(%q): want a repository of owner o", repo)
	}
	if err := os.Symlink(o.Repository(), filepath.Join(o.root, "server", "o", name+".git")); err != nil {
		t.Fatalf("Serve(%q): %v", repo, err)
	}
}

// Clone gives the test a worktree with every named fixture commit, every commit Commit or Push put
// on the origin before the call, and the origin's branches as remote-tracking refs, as a clone
// sets them: it copies the clone of the test binary's origin into a directory of the test's,
// points the copy's origin remote at this origin and fetches its refs (fetchRefs), which
// brings what the test put there.
func (o *Origin) Clone(t testing.TB) string {
	t.Helper()
	built := requireTemplate(t)
	work := filepath.Join(t.TempDir(), "work")
	if err := os.CopyFS(work, os.DirFS(filepath.Join(built.dir, "work"))); err != nil {
		t.Fatalf("copy the template clone: %v", err)
	}
	o.Git(t, work, "config", "remote.origin.url", o.URL()+"/o/r.git")
	if err := o.fetchRefs(t.Context(), work); err != nil {
		t.Fatal(err)
	}
	return work
}

// clone clones o/r of the origin into work, running in work's parent directory, with no worktree
// checked out, then fetches the origin's refs into it (fetchRefs).
func (o *Origin) clone(ctx context.Context, work string) error {
	if _, err := o.run(ctx, filepath.Dir(work), nil, "clone", "--quiet", "--no-checkout", o.URL()+"/o/r.git", work); err != nil {
		return err
	}
	return o.fetchRefs(ctx, work)
}

// fetchRefs fetches into work, a clone of o/r, every ref under refs/fixture/ of its origin,
// where origin.sh, Commit and Push put each commit and which a clone's default refspec leaves out,
// and each branch of the origin into refs/remotes/origin/, as a clone sets them: a copy of the
// binary's clone holds the branches the binary's origin had, and a test may have moved the
// origin's main since (cmd/dispatch's merge bot runtime rows, whose staging check reads
// origin/main).
func (o *Origin) fetchRefs(ctx context.Context, work string) error {
	_, err := o.run(ctx, work, nil, "fetch", "--quiet", "origin", "+refs/fixture/*:refs/fixture/*", "+refs/heads/*:refs/remotes/origin/*")
	return err
}

// Environment is the whole environment of the fixture's git commands: a HOME of the test's own,
// no system or global configuration, no template directory, no prompt, and the fixture's file
// origin allowed. No variable of the test process reaches them. The git that runs is the one on
// the test process's PATH, and it finds its own helpers through its exec path. An empty
// GIT_TEMPLATE_DIR copies no template into a repository the fixture makes: git's own template
// directory is a host path that no test target declares.
//
// Automatic maintenance is off for these commands because detached Git maintenance can keep
// mutating fixture repositories after a command returns and invalidate repository snapshot
// assertions. testdata/origin.sh sets the same keys on the bare origin for receive-pack.
func (o *Origin) Environment() []string {
	return []string{"HOME=" + o.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TEMPLATE_DIR=", "GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=3", "GIT_CONFIG_KEY_0=protocol.file.allow", "GIT_CONFIG_VALUE_0=always",
		"GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0",
		"GIT_CONFIG_KEY_2=maintenance.auto", "GIT_CONFIG_VALUE_2=false"}
}

// Git runs git in dir with the fixture's environment and returns its trimmed output.
func (o *Origin) Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	return o.GitWithEnv(t, dir, nil, args...)
}

// GitWithEnv is Git with env added to the fixture's environment.
func (o *Origin) GitWithEnv(t testing.TB, dir string, env []string, args ...string) string {
	t.Helper()
	out, err := o.run(t.Context(), dir, env, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// run is GitWithEnv answering the command's error, with its output, rather than failing a test,
// for a caller with no test (buildTemplate) or one that fails it itself.
func (o *Origin) run(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	out, err := o.command(ctx, dir, env, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// committerName and committerEmail are the author and committer of every commit the fixture's
// git makes (command) and of every commit Import and Commit write (fixtureIdentity).
const committerName, committerEmail = "CI test", "ci-test@example.com"

// command is the git command run and each fast-import start: git with the fixture's committer, in
// dir, under the fixture's environment with env added.
func (o *Origin) command(ctx context.Context, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=" + committerName, "-c", "user.email=" + committerEmail}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(o.Environment(), env...)
	return cmd
}

// Commit commits files, each slash-separated path with its content, on parent in work, a
// worktree Clone made, puts the commit on the origin under refs/fixture/<sha>, which the worker
// fetches by its SHA, and returns its SHA. It makes the commit in work with one git fast-import,
// as Import does, so it checks out no parent and moves no HEAD: work's worktree, index and HEAD
// stay as they are, and a commit a test makes by hand in work starts from a checkout of its own.
// Where the origin holds parent (a named fixture commit, or one Commit wrote or Push sent), Commit
// writes the same commit, with the same author and committer line and so the same SHA, into the
// origin's repository with a second fast-import; where it does not, as for a merge the test made
// by hand in work and never pushed, it pushes the commit (Push), which sends parent with it. It
// fails the test as Import does, and where the origin's fast-import answers another SHA.
func (o *Origin) Commit(t testing.TB, work, parent, message string, files map[string]string) string {
	t.Helper()
	identity := fixtureIdentity()
	commit := []ImportedCommit{{Parent: parent, Message: message, Files: files}}
	sha := o.fastImport(t, work, importRef(), identity, commit)[0]
	if !o.holds(parent) {
		o.Push(t, work, sha)
		return sha
	}
	if got := o.fastImport(t, o.Repository(), "refs/fixture/"+sha, identity, commit)[0]; got != sha {
		t.Fatalf("git fast-import wrote commit %s into the origin, where it wrote %s in %s", got, sha, work)
	}
	o.hold(sha)
	return sha
}

// An ImportedCommit is one commit Import makes. Parent is a commit's SHA, or #<i> for the i-th
// commit of the same Import, counted from 0, which must come before this one. Files are written
// over Parent's tree, each slash-separated path with its content, as Commit writes them; with
// none, the commit has Parent's tree.
type ImportedCommit struct {
	Parent, Message string
	Files           map[string]string
}

// importCalls numbers the fast-imports Import and Commit run in a worktree, so that the ref one
// writes is never that of another on the same clone: fast-import refuses to move an existing ref
// to a commit that does not descend from the one it names.
var importCalls atomic.Int64

// importRef is a ref under refs/imported/ that no other fast-import of the test binary writes
// (importCalls).
func importRef() string { return fmt.Sprintf("refs/imported/%d", importCalls.Add(1)) }

// Import makes commits in work, a worktree Clone made, with one git fast-import, and answers their
// SHAs in order. Each commit has the fixture's author and committer at the current second
// (fixtureIdentity), as a commit Git makes has, its Message ending in exactly one newline, as git
// commit-tree -m writes it, and each of its files mode 100644, as Commit's are. fast-import
// commits on a ref, so the call's commits share one of its own under refs/imported/, which ends at
// the last of them: a ref for each commit is a file for each, about 0.2 s for 300 commits in a
// gVisor sandbox. work's worktree, index and HEAD stay as they are. Import pushes nothing: Push
// sends the commits the origin must serve, each by its SHA.
//
// It fails the test on a Parent #<i> that names no earlier commit of the call, on a path that
// holds a newline or starts with a double quote, which fast-import would read as a quoted path,
// and on a fast-import failure, with its output.
func (o *Origin) Import(t testing.TB, work string, commits ...ImportedCommit) []string {
	t.Helper()
	return o.fastImport(t, work, importRef(), fixtureIdentity(), commits)
}

// fixtureIdentity is the author and committer line of each commit Import and Commit write: the
// fixture's committer at the current second, as a commit the fixture's git makes has.
func fixtureIdentity() string {
	return fmt.Sprintf("%s <%s> %d +0000", committerName, committerEmail, time.Now().Unix())
}

// importStream is the git fast-import stream that makes commits on ref, the i-th with mark :i+1
// and identity as its author and committer, as Import says, and then asks for each commit's SHA in
// order (get-mark). It fails the test on a Parent #<i> that names no earlier commit and on a path
// fast-import would read as quoted.
func importStream(t testing.TB, ref, identity string, commits []ImportedCommit) *bytes.Buffer {
	t.Helper()
	var stream bytes.Buffer
	// data writes s in the exact-length form, which carries any bytes.
	data := func(s string) { fmt.Fprintf(&stream, "data %d\n%s\n", len(s), s) }
	for i, c := range commits {
		from := c.Parent
		if n, ok := strings.CutPrefix(c.Parent, "#"); ok {
			j, err := strconv.Atoi(n)
			if err != nil || j < 0 || j >= i {
				t.Fatalf("commit %d's parent %q names no earlier commit of the call", i, c.Parent)
			}
			from = fmt.Sprintf(":%d", j+1)
		}
		fmt.Fprintf(&stream, "commit %s\nmark :%d\nauthor %s\ncommitter %s\n", ref, i+1, identity, identity)
		data(strings.TrimRight(c.Message, "\n") + "\n")
		fmt.Fprintf(&stream, "from %s\n", from)
		for _, path := range slices.Sorted(maps.Keys(c.Files)) {
			if strings.Contains(path, "\n") || strings.HasPrefix(path, `"`) {
				t.Fatalf("path %q holds a newline or starts with a double quote, which fast-import would read as quoted", path)
			}
			fmt.Fprintf(&stream, "M 100644 inline %s\n", path)
			data(c.Files[path])
		}
	}
	// With no --cat-blob-fd, fast-import answers each get-mark on its stdout.
	for i := range commits {
		fmt.Fprintf(&stream, "get-mark :%d\n", i+1)
	}
	return &stream
}

// fastImport makes commits in dir's repository on ref with one git fast-import of importStream,
// and answers their SHAs in order. It fails the test on a fast-import failure, with its output,
// and on an answer of another count of SHAs.
func (o *Origin) fastImport(t testing.TB, dir, ref, identity string, commits []ImportedCommit) []string {
	t.Helper()
	cmd := o.command(t.Context(), dir, nil, "fast-import", "--quiet")
	cmd.Stdin = importStream(t, ref, identity, commits)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git fast-import: %v\n%s%s", err, stdout.Bytes(), stderr.Bytes())
	}
	shas := strings.Fields(stdout.String())
	if len(shas) != len(commits) {
		t.Fatalf("git fast-import answered %d SHAs for %d commits: %q", len(shas), len(commits), stdout.String())
	}
	return shas
}

// pendingRef is the ref commitOnOrigin's fast-import commits on, since the name of the commit's
// fixture ref is its SHA, which fast-import makes. The same fast-import resets it to no commit
// before it ends, so it never writes it.
const pendingRef = "refs/pending"

// commitOnOrigin commits files, each slash-separated path with its content, on parent, a commit
// the origin holds, straight into the origin's repository under refs/fixture/<sha>, with one git
// fast-import and no worktree, and answers its SHA. fast-import makes the commit on pendingRef and
// answers its SHA (get-mark) on its stdout while it runs; the same fast-import then puts the
// commit on refs/fixture/<sha> and resets pendingRef to no commit. It fails the test as Import
// does, with fast-import's stderr.
func (o *Origin) commitOnOrigin(t testing.TB, parent, message string, files map[string]string) string {
	t.Helper()
	stream := importStream(t, pendingRef, fixtureIdentity(), []ImportedCommit{{Parent: parent, Message: message, Files: files}})
	cmd := o.command(t.Context(), o.Repository(), nil, "fast-import", "--quiet")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("git fast-import's stdin: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("git fast-import's stdout: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start git fast-import: %v", err)
	}
	sha, err := func() (string, error) {
		if _, err := stream.WriteTo(stdin); err != nil {
			return "", fmt.Errorf("write the commit: %w", err)
		}
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil {
			return "", fmt.Errorf("read the commit's SHA: %w", err)
		}
		sha := strings.TrimSuffix(line, "\n")
		if _, err := fmt.Fprintf(stdin, "reset refs/fixture/%s\nfrom :1\n\nreset %s\n\n", sha, pendingRef); err != nil {
			return "", fmt.Errorf("put commit %s on its fixture ref: %w", sha, err)
		}
		return sha, nil
	}()
	// fast-import ends at the end of its input, so stdin closes before the wait.
	closed := stdin.Close()
	if err = errors.Join(err, closed, cmd.Wait()); err != nil {
		t.Fatalf("git fast-import into the origin: %v\n%s", err, stderr.Bytes())
	}
	o.hold(sha)
	return sha
}

// Push pushes each of shas from work to the origin under refs/fixture/<sha>, which the worker
// fetches by its SHA, and records that the origin holds each.
func (o *Origin) Push(t testing.TB, work string, shas ...string) {
	t.Helper()
	args := []string{"push", "--quiet", "origin"}
	for _, sha := range shas {
		args = append(args, sha+":refs/fixture/"+sha)
	}
	o.Git(t, work, args...)
	o.hold(shas...)
}

// holds reports whether the origin is known to hold commit sha (held).
func (o *Origin) holds(sha string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.held[sha]
}

// hold records that the origin holds each of shas.
func (o *Origin) hold(shas ...string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, sha := range shas {
		o.held[sha] = true
	}
}

// MoveAway moves the origin's repository aside, so every fetch from it fails until MoveBack.
func (o *Origin) MoveAway(t testing.TB) {
	t.Helper()
	if err := os.Rename(o.Repository(), o.Repository()+".away"); err != nil {
		t.Fatal(err)
	}
}

// MoveBack puts back the repository MoveAway moved aside.
func (o *Origin) MoveBack(t testing.TB) {
	t.Helper()
	if err := os.Rename(o.Repository()+".away", o.Repository()); err != nil {
		t.Fatal(err)
	}
}

// Repository is repo o/r's bare repository under URL, the directory a test that adds a hook or
// reads its configuration names.
func (o *Origin) Repository() string { return filepath.Join(o.root, "server", "o", "r.git") }
