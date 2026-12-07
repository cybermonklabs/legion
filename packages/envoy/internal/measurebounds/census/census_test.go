package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// censusRootVariable names the module root these tests read (Decision 1 of INFRA-8447's plan):
// c-census's command sets it to the absolute root it passes the census.
const censusRootVariable = "ENVOY_CENSUS_ROOT"

// censusRoot is the module root censusRootVariable names. Without it the test skips: each test
// here type-checks a whole module (the package's doc says why that runs in a build Job).
func censusRoot(t *testing.T) string {
	t.Helper()
	root := os.Getenv(censusRootVariable)
	if root == "" {
		t.Skipf("%s is not set: this test type-checks a whole module, heavy work that runs in a build Job with %s set to the module's absolute root", censusRootVariable, censusRootVariable)
	}
	if !filepath.IsAbs(root) {
		t.Fatalf("%s=%s is not an absolute path", censusRootVariable, root)
	}
	return root
}

// censusAwk is c-census's awk program, byte for byte, as its command runs it over the census.
const censusAwk = `$1 == "UNKNOWN:" {print; u++} $1 == "SKIP" {print; k++; if ($2 ~ /^github[.]com\/sjawhar\/envoy\/cmd\//) c++} $1 == "REQ" && $3 ~ /Conn[.]Request/ {print; b++} $1 == "VALUE" && $3 ~ /Conn[)][.](Request|PublishRequest)/ {print; v++} $1 == "LOCAL" && $3 == "nats.Conn.PublishRequest" {print; if ($2 ~ /^internal\/bus\/session_pull[.]go:/) s++; else if ($2 ~ /^internal\/dispatch\/agentstream\/agentstream[.]go:/) a++; else o++} END {print k + 0 " packages left out, " c + 0 " of them binaries under cmd/"; if (u) exit 2; exit !(b == 0 && v == 0 && s == 1 && a == 1 && o == 0 && c == 0)}
`

// censusOf runs the census with args as its command does, and returns what it writes to its
// standard output and to its standard error, and its exit code.
func censusOf(args ...string) (string, string, int) {
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return stdout.String(), stderr.String(), code
}

// checkOf runs c-census's awk over a census's output, and returns what it prints and its exit code.
func checkOf(t *testing.T, census string) (string, int) {
	t.Helper()
	awk := exec.Command("awk", censusAwk)
	awk.Stdin = strings.NewReader(census)
	var stdout, stderr bytes.Buffer
	awk.Stdout, awk.Stderr = &stdout, &stderr
	err := awk.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run c-census's awk: %v\n%s", err, stderr.String())
	}
	if stderr.Len() > 0 {
		t.Fatalf("c-census's awk wrote to its standard error: %s", stderr.String())
	}
	return stdout.String(), awk.ProcessState.ExitCode()
}

func TestTheCensusOfACleanTreePrintsOnlyThePermittedLines(t *testing.T) {
	root := censusRoot(t)
	census, stderr, _ := censusOf(root)
	printed, code := checkOf(t, census)
	if code != 0 {
		t.Fatalf("c-census's awk exited %d over the census of %s, where a clean tree exits 0; it printed:\n%s\nthe census wrote to its standard error:\n%s", code, root, printed, stderr)
	}
	t.Logf("c-census's awk printed:\n%s", printed)
}

func TestTheCensusOfAModuleWithNoPackageIsUnknown(t *testing.T) {
	censusRoot(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/empty\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The empty module belongs to no workspace: a GOWORK of the caller's would make go list refuse it.
	t.Setenv("GOWORK", "off")
	census, stderr, code := censusOf(root)
	if want := "UNKNOWN: loaded no packages\n"; census != want || code != 2 {
		t.Fatalf("the census of a module with no package printed %q and exited %d, want %q and 2; its standard error:\n%s", census, code, want, stderr)
	}
	printed, code := checkOf(t, census)
	if want := "UNKNOWN: loaded no packages\n0 packages left out, 0 of them binaries under cmd/\n"; printed != want || code != 2 {
		t.Fatalf("c-census's awk printed %q and exited %d over it, want %q and 2", printed, code, want)
	}
}

// plant is one tree of c-census's negative control: a file added to a copy of the module, and
// what the census and the check print for it beside the unplanted tree.
type plant struct {
	name string
	// dir is the package the file goes in, relative to the module root, and source the file,
	// whose first line takes the package's name.
	dir, file, source string
	// added are the census's lines that the unplanted tree's lack; removedDir is the package whose
	// REQ, LOCAL and VALUE lines the plant takes out, every one of them, and none else's.
	added      []string
	removedDir string
	// printed is the line the check prints for the plant, and binaries how many more binaries
	// under cmd/ its last line counts left out than the unplanted tree's.
	printed  string
	binaries int
}

// Each plant's call is on line 7 of its file, as c-census's negative control records it.
const (
	plantedRequest = `package %s

import "github.com/nats-io/nats.go"

// censusPlantedRequest is a plant of TestTheCensusFindsEachPlantedRequest: an unbound request.
func censusPlantedRequest(conn *nats.Conn) {
	_, _ = conn.Request("census.control", nil, 0)
}
`
	plantedPublishRequest = `package %s

import "github.com/nats-io/nats.go"

// censusPlantedPublishRequest is a plant of TestTheCensusFindsEachPlantedRequest.
func censusPlantedPublishRequest(conn *nats.Conn) {
	_ = conn.PublishRequest("census.control", "census.reply", nil)
}
`
	plantedValue = `package %s

import "github.com/nats-io/nats.go"

// censusPlantedValue is a plant of TestTheCensusFindsEachPlantedRequest: a request as a value.
func censusPlantedValue(conn *nats.Conn) {
	request := conn.Request
	_ = request
}
`
	plantedTesting = `package %s

import (
	"testing"

	"github.com/nats-io/nats.go"
)

var _ = testing.Testing

// censusPlantedRequest is a plant of TestTheCensusFindsEachPlantedRequest: an unbound request in
// a package that imports testing.
func censusPlantedRequest(conn *nats.Conn) {
	_, _ = conn.Request("census.control", nil, 0)
}
`
)

func TestTheCensusFindsEachPlantedRequest(t *testing.T) {
	root := censusRoot(t)
	module, err := modulePath(root)
	if err != nil {
		t.Fatal(err)
	}
	files := moduleFiles(t, root)
	// Every tree is copied to the same path, so the build cache keeps the packages a plant does not
	// reach from one tree to the next.
	tree := filepath.Join(t.TempDir(), filepath.Base(root))
	fresh := func(t *testing.T) {
		t.Helper()
		if err := os.RemoveAll(tree); err != nil {
			t.Fatal(err)
		}
		copyFiles(t, root, tree, files)
	}

	fresh(t)
	packages := listPackages(t, tree, module)
	onlyTested := packageOnlyTestsImport(t, packages, module)
	unplanted := censusLines(t, tree)
	unplantedCheck, _ := checkOf(t, joinLines(unplanted))
	unplantedBinaries := binariesLeftOut(t, unplantedCheck)
	for _, dir := range []string{"internal/bus", "cmd/listener", onlyTested.dir} {
		if p := packages[dir]; p == nil || slices.Contains(unplanted, "SKIP "+p.ImportPath) {
			t.Fatalf("the unplanted tree has no package %s that the census scans, so a plant there proves nothing", dir)
		}
	}

	plants := []plant{
		{
			name: "an unbound request in internal/bus", dir: "internal/bus", file: "census_control.go", source: plantedRequest,
			added:   []string{"REQ internal/bus/census_control.go:7 nats.Conn.Request"},
			printed: "REQ internal/bus/census_control.go:7 nats.Conn.Request",
		},
		{
			name: "a PublishRequest in internal/bus", dir: "internal/bus", file: "census_control_publish.go", source: plantedPublishRequest,
			added:   []string{"LOCAL internal/bus/census_control_publish.go:7 nats.Conn.PublishRequest"},
			printed: "LOCAL internal/bus/census_control_publish.go:7 nats.Conn.PublishRequest",
		},
		{
			name: "an unbound request in a package only tests import", dir: onlyTested.dir, file: "census_control.go", source: plantedRequest,
			added:   []string{"REQ " + onlyTested.dir + "/census_control.go:7 nats.Conn.Request"},
			printed: "REQ " + onlyTested.dir + "/census_control.go:7 nats.Conn.Request",
		},
		{
			name: "an unbound request in cmd/listener beside an import of testing", dir: "cmd/listener", file: "census_control.go", source: plantedTesting,
			added:      []string{"SKIP " + module + "/cmd/listener"},
			removedDir: "cmd/listener",
			printed:    "SKIP " + module + "/cmd/listener",
			binaries:   1,
		},
		{
			name: "a request taken as a value in internal/bus", dir: "internal/bus", file: "census_control_value.go", source: plantedValue,
			added:   []string{"VALUE internal/bus/census_control_value.go:7 (*nats.Conn).Request"},
			printed: "VALUE internal/bus/census_control_value.go:7 (*nats.Conn).Request",
		},
	}
	for _, p := range plants {
		t.Run(p.name, func(t *testing.T) {
			fresh(t)
			file := filepath.Join(tree, filepath.FromSlash(p.dir), p.file)
			if _, err := os.Lstat(file); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("%s is in the tree already, so the plant cannot be its own file", file)
			}
			if err := os.WriteFile(file, fmt.Appendf(nil, p.source, packages[p.dir].Name), 0o644); err != nil {
				t.Fatal(err)
			}
			planted := censusLines(t, tree)
			printed, code := checkOf(t, joinLines(planted))
			if code != 1 {
				t.Errorf("c-census's awk exited %d over the planted tree, want 1; it printed:\n%s", code, printed)
			}
			if !slices.Contains(strings.Split(printed, "\n"), p.printed) {
				t.Errorf("c-census's awk did not print %q for the plant; it printed:\n%s", p.printed, printed)
			}
			if got := binariesLeftOut(t, printed); got != unplantedBinaries+p.binaries {
				t.Errorf("c-census's awk counts %d binaries under cmd/ left out, want %d, the unplanted tree's %d and %d more", got, unplantedBinaries+p.binaries, unplantedBinaries, p.binaries)
			}
			added, removed := lineChanges(unplanted, planted)
			if !slices.Equal(added, p.added) {
				t.Errorf("the census of the planted tree adds the lines %q to the unplanted tree's, want %q", added, p.added)
			}
			// A plant that leaves its package out drops that package's lines on purpose: each line
			// dropped must be a line of a file of removedDir, of no other package, and every line of
			// removedDir's files goes. Any other plant drops nothing.
			var dirLines []string
			for _, line := range unplanted {
				if p.removedDir != "" && siteDir(line) == p.removedDir {
					dirLines = append(dirLines, line)
				}
			}
			slices.Sort(dirLines)
			for _, line := range removed {
				if p.removedDir == "" || siteDir(line) != p.removedDir {
					t.Errorf("the census of the planted tree drops %q of the unplanted tree's lines, which is no line of a file of %q", line, p.removedDir)
				}
			}
			if p.removedDir != "" && !slices.Equal(removed, dirLines) {
				t.Errorf("the census of the planted tree drops %d lines of the unplanted tree's, where %s's files have %d: it drops %q, want %q", len(removed), p.removedDir, len(dirLines), removed, dirLines)
			}
			// In a package left out, the planted request is printed nowhere.
			if p.removedDir != "" {
				for _, line := range planted {
					if fields := strings.Fields(line); len(fields) == 3 && strings.HasPrefix(fields[1], p.dir+"/"+p.file+":") {
						t.Errorf("the census printed %q for the plant, in %s, which it leaves out", line, p.dir)
					}
				}
			}
		})
	}
}

// siteDir is the package directory of a census line's file, "" for a line that names no file.
func siteDir(line string) string {
	fields := strings.Fields(line)
	if len(fields) != 3 || fields[0] == "SKIP" {
		return ""
	}
	file, _, _ := strings.Cut(fields[1], ":")
	return path.Dir(file)
}

// censusLines are the lines the census prints for root, without their newlines; it fails the
// test unless the census exits 0.
func censusLines(t *testing.T, root string) []string {
	t.Helper()
	census, stderr, code := censusOf(root)
	if code != 0 {
		t.Fatalf("the census of %s exited %d, want 0:\n%s\nits standard error:\n%s", root, code, census, stderr)
	}
	if census == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(census, "\n"), "\n")
}

// joinLines is lines as the census printed them, each ended by a newline.
func joinLines(lines []string) string {
	var joined strings.Builder
	for _, line := range lines {
		joined.WriteString(line + "\n")
	}
	return joined.String()
}

// lineChanges are the lines planted holds more often than unplanted, and those it holds less
// often, each sorted.
func lineChanges(unplanted, planted []string) (added, removed []string) {
	count := map[string]int{}
	for _, line := range planted {
		count[line]++
	}
	for _, line := range unplanted {
		count[line]--
	}
	for line, n := range count {
		for ; n > 0; n-- {
			added = append(added, line)
		}
		for ; n < 0; n++ {
			removed = append(removed, line)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}

// binariesLeftOut is the count of binaries under cmd/ left out that the check's last line prints.
func binariesLeftOut(t *testing.T, printed string) int {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(printed, "\n"), "\n")
	var packages, binaries int
	if _, err := fmt.Sscanf(lines[len(lines)-1], "%d packages left out, %d of them binaries under cmd/", &packages, &binaries); err != nil {
		t.Fatalf("c-census's awk printed no count as its last line: %v\n%s", err, printed)
	}
	return binaries
}

// moduleFiles are the files of the module at root that git holds or would hold, tracked or not
// but not ignored, as paths relative to root.
func moduleFiles(t *testing.T, root string) []string {
	t.Helper()
	listed := gitIn(t, root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	return strings.FieldsFunc(listed, func(r rune) bool { return r == 0 })
}

// copyFiles copies files, relative to from, to the same paths under to; a file listed but gone
// from the working tree is left out, and a link is copied as a link.
func copyFiles(t *testing.T, from, to string, files []string) {
	t.Helper()
	for _, name := range files {
		source, target := filepath.Join(from, name), filepath.Join(to, name)
		info, err := os.Lstat(source)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			link, err := os.Readlink(source)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(link, target); err != nil {
				t.Fatal(err)
			}
			continue
		}
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, data, info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
}

// gitIn runs git in dir, on dir's own repository: git's variables that name another repository
// are taken out of its environment. It fails the test unless git exits 0, and returns its output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	output, err := gitCommand(dir, args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, exit.Stderr)
		}
		t.Fatalf("git %s in %s: %v", strings.Join(args, " "), dir, err)
	}
	return string(output)
}

func gitCommand(dir string, args ...string) *exec.Cmd {
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	command.Dir = dir
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		switch name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_NAMESPACE":
		default:
			command.Env = append(command.Env, variable)
		}
	}
	return command
}

// modulePackage is what the plants read of one package of the module.
type modulePackage struct {
	ImportPath, Name, Dir              string
	Imports, TestImports, XTestImports []string
	Module                             *struct{ Path string }
	// dir is Dir relative to the module root.
	dir string
}

// listPackages are the packages of the module at root, by directory relative to root.
func listPackages(t *testing.T, root, module string) map[string]*modulePackage {
	t.Helper()
	list := exec.Command("go", "list", "-e", "-json=ImportPath,Name,Dir,Imports,TestImports,XTestImports,Module", "./...")
	list.Dir = root
	var stderr bytes.Buffer
	list.Stderr = &stderr
	output, err := list.Output()
	if err != nil {
		t.Fatalf("go list ./... in %s: %v\n%s", root, err, stderr.String())
	}
	packages := map[string]*modulePackage{}
	for decoder := json.NewDecoder(bytes.NewReader(output)); ; {
		p := new(modulePackage)
		if err := decoder.Decode(p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("read go list's answer in %s: %v", root, err)
		}
		if p.Module == nil || p.Module.Path != module {
			continue
		}
		relative, err := filepath.Rel(root, p.Dir)
		if err != nil {
			t.Fatal(err)
		}
		p.dir = filepath.ToSlash(relative)
		packages[p.dir] = p
	}
	return packages
}

// packageOnlyTestsImport is the package plant (3) of c-census's negative control goes in, found
// at the tree by the control's words, since the package it named has a product importer since
// (Departure 4 of INFRA-8447's plan): the first by import path of the packages of the module that
// no non-test file of the module imports, that a _test.go file of the module imports, and that
// the census's rule does not leave out, so that it imports no testing.
func packageOnlyTestsImport(t *testing.T, packages map[string]*modulePackage, module string) *modulePackage {
	t.Helper()
	byPath := map[string]*modulePackage{}
	imported, testImported := map[string]bool{}, map[string]bool{}
	for _, p := range packages {
		byPath[p.ImportPath] = p
		for _, path := range p.Imports {
			imported[path] = true
		}
		for _, path := range slices.Concat(p.TestImports, p.XTestImports) {
			testImported[path] = true
		}
	}
	left := map[string]bool{}
	done := map[string]bool{}
	var leftOut func(p *modulePackage) bool
	leftOut = func(p *modulePackage) bool {
		if !done[p.ImportPath] {
			done[p.ImportPath] = true
			for _, path := range p.Imports {
				if dependency := byPath[path]; path == "testing" || dependency != nil && leftOut(dependency) {
					left[p.ImportPath] = true
				}
			}
		}
		return left[p.ImportPath]
	}
	var candidates []*modulePackage
	for _, p := range packages {
		if p.Name != "main" && !imported[p.ImportPath] && testImported[p.ImportPath] && !leftOut(p) {
			candidates = append(candidates, p)
		}
	}
	if len(candidates) == 0 {
		t.Fatalf("no package of %s is imported by a _test.go file alone and imports no testing, so plant (3) has no place", module)
	}
	slices.SortFunc(candidates, func(a, b *modulePackage) int { return strings.Compare(a.ImportPath, b.ImportPath) })
	t.Logf("plant (3) goes in %s, the first of the %d packages that only _test.go files import and the census does not leave out", candidates[0].ImportPath, len(candidates))
	return candidates[0]
}

// census4278Commit is #4278's census commit: the merge head whose lines its body's census table
// gives (testdata/4278-census.md, its section "### Census").
const (
	census4278Commit = "59f34a9dd3"
	census4278Branch = "refs/heads/fix/INFRA-4150-request-lost-reply"
)

// The REQ lines that no row covers and that the census table answers otherwise (direction (b)
// of TestTheCensusFindsEachRequestSiteOf4278sTable): the file the table's preamble covers whole,
// and the two kinds of call that wait for an answer only in some forms.
const (
	boundJetStreamFile     = "internal/bus/bound_jetstream.go"
	boundJetStreamPreamble = "The 16 this branch adds are the wrappers in bound_jetstream.go"
	// unsubscribe is kind 3: it sends a request only for a JetStream subscription whose consumer
	// nats.go made.
	unsubscribe = "nats.Subscription.Unsubscribe"
)

// acknowledgements are kind 2: a message's acknowledgement waits for the server's answer only
// under nats.Context or nats.AckWait.
var acknowledgements = map[string]bool{"nats.Msg.Ack": true, "nats.Msg.NakWithDelay": true, "nats.Msg.InProgress": true}

// elsewhereMark is the mark of a row whose call site the table gives at another commit or pull
// request: "(at 5f4bc14267)", "(#4807, at c8622e7d86)", "(#4807)".
var elsewhereMark = regexp.MustCompile(`\((at [0-9a-f]{7,40}|#[0-9][^)]*)\)`)

// TestTheCensusFindsEachRequestSiteOf4278sTable holds the census's REQ lines to the census table
// of #4278's body, which a go/packages walk of every call of nats.go found at #4278's census
// commit (Decision 3 of INFRA-8447's plan), in both directions, as INFRA-8447's architect decided
// (dispatch://INFRA-8447/comment/a6c1907b-7512-4367-b40a-700dd333f163). The census runs on
// packages/envoy at that commit, and the table is read by this rule (census4278Rows):
//
//   - A row's first cell names its files, each a path relative to packages/envoy, or a bare name
//     (kv.go, reaper.go) in the directory of the file before it in the cell. After a file come its
//     lines (":295", ":436, 646, 665-676"), a range covering each line in it, and the functions in
//     backquotes that follow it (`requestConfirmed`, `PendingForward.Wait`); a bare ":99" is a
//     line of the file before it. In the row's other cells, "at :81" is a line of the last file
//     of its first cell (the agent-stream replay's call before #4286). A path that names no
//     .go file names a directory (internal/bus/bustest, loadtest/*): the row covers every file
//     under it.
//   - A row covers a census line when the line's file is one of the row's files, and the row
//     gives that file no line and no function (the whole file, as for requests_under.go), or lists
//     that line or a range holding it, or names the function that holds it: Recv.Method, or a
//     bare name that is the function's, or the method's name. A line in a function literal is in
//     the named function that holds it. The lines the table marks "(at <commit>)" are matched as
//     written.
//   - A row whose last cell says first that it is no request ("a dial, not a request", "sends
//     nothing") is a false hit of #4278's walk, and covers no REQ line.
//
// Direction (b): each REQ line is covered by a row that is a request, or it is one of these, each
// logged with its reason:
//
//   - a line of internal/bus/bound_jetstream.go, which the table's preamble covers whole: "The 16
//     this branch adds are the wrappers in bound_jetstream.go" (the test fails if the fixture no
//     longer says so);
//   - kind 2, a call of nats.Msg.Ack, NakWithDelay or InProgress, which waits for the server's
//     answer only with nats.Context or nats.AckWait: nats.go v1.55.0 js.go:3785, in Msg.ackReply,
//     sets sync = sync || usesCtx || usesWait;
//   - kind 3, a call of nats.Subscription.Unsubscribe, which sends a request only for a JetStream
//     subscription whose consumer nats.go made: nats.go v1.55.0 nats.go:5477-5499 calls
//     deleteConsumer only when s.jsi != nil && s.jsi.dc, and js.go:1472-1487, deleteConsumer,
//     waits for js.DeleteConsumer.
//
// Every other REQ line fails, and so does each REQ line a row that is no request covers.
//
// Direction (a): each row that names a request covers at least one REQ line of 59f34a9dd3's tree,
// but for two kinds of row, each logged with its reason:
//
//   - a row whose request is a PublishRequest (its Request cell names `PublishRequest`, or the
//     session consumer's pull, which sends its batch request with one) covers at least one LOCAL
//     nats.Conn.PublishRequest line instead;
//   - a row whose first cell marks it at another commit or pull request (elsewhereMark) describes
//     that tree, not 59f34a9dd3's, when its files hold no nats.go call where it names one at
//     59f34a9dd3: each file is gone, or the census prints no line the row covers there. Where
//     they hold one, the row is checked as any other.
//
// Every other row that names a request and covers no REQ line fails. The row that names test and
// load-test tools by directory names no request.
func TestTheCensusFindsEachRequestSiteOf4278sTable(t *testing.T) {
	root := censusRoot(t)
	if err := gitCommand(root, "cat-file", "-e", census4278Commit+"^{commit}").Run(); err != nil {
		gitIn(t, root, "fetch", "origin", census4278Branch)
	}
	top := strings.TrimSpace(gitIn(t, root, "rev-parse", "--show-toplevel"))
	prefix := strings.TrimSpace(gitIn(t, root, "rev-parse", "--show-prefix"))
	if prefix == "" {
		t.Fatalf("%s is the top of its repository, where packages/envoy is a directory of it", root)
	}
	tmp := t.TempDir()
	archive := gitCommand(top, "archive", census4278Commit, "--", prefix)
	extract := exec.Command("tar", "-x", "-C", tmp)
	extract.Dir = tmp
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	extract.Stdin = pipe
	var archiveErr, extractErr bytes.Buffer
	archive.Stderr, extract.Stderr = &archiveErr, &extractErr
	if err := archive.Start(); err != nil {
		t.Fatal(err)
	}
	if err := extract.Run(); err != nil {
		t.Fatalf("tar -x of git archive %s -- %s: %v\n%s", census4278Commit, prefix, err, extractErr.String())
	}
	if err := archive.Wait(); err != nil {
		t.Fatalf("git archive %s -- %s: %v\n%s", census4278Commit, prefix, err, archiveErr.String())
	}
	tree := filepath.Join(tmp, filepath.FromSlash(prefix))

	const fixture = "testdata/4278-census.md"
	rows := census4278Rows(t, fixture)
	if text, err := os.ReadFile(fixture); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(text), boundJetStreamPreamble) {
		t.Fatalf("%s no longer says %q, the sentence that covers the REQ lines of %s", fixture, boundJetStreamPreamble, boundJetStreamFile)
	}

	sites := censusSites(t, tree)

	// Direction (b): each REQ line is in a row that is a request, or the table answers it otherwise.
	requests := 0
	covered := map[*censusRow]int{}
	var problems []string
	for _, s := range sites {
		if s.kind != "REQ" {
			continue
		}
		requests++
		inRequest, inNoRequest := false, false
		for _, row := range rows {
			if row.covers(s.file, s.line, s.function) {
				if row.notARequest {
					inNoRequest = true
				} else {
					inRequest = true
					covered[row]++
				}
			}
		}
		switch {
		case inNoRequest:
			problems = append(problems, fmt.Sprintf("%s, in %s, is in a row of #4278's census table that is no request", s.text, s.function))
		case inRequest:
		case s.file == boundJetStreamFile:
			t.Logf("%s, in %s, is in no row: its file is covered by the table's preamble, %q", s.text, s.function, boundJetStreamPreamble)
		case acknowledgements[s.callee]:
			t.Logf("%s, in %s, is in no row: kind 2, an acknowledgement, which waits for the server's answer only with nats.Context or nats.AckWait (nats.go v1.55.0 js.go:3785, Msg.ackReply: sync = sync || usesCtx || usesWait)", s.text, s.function)
		case s.callee == unsubscribe:
			t.Logf("%s, in %s, is in no row: kind 3, an unsubscribe, which sends a request only for a JetStream subscription whose consumer nats.go made (nats.go v1.55.0 nats.go:5477-5499 calls deleteConsumer only when s.jsi != nil && s.jsi.dc; js.go:1472-1487, deleteConsumer, waits for js.DeleteConsumer)", s.text, s.function)
		default:
			problems = append(problems, fmt.Sprintf("%s, in %s, is in no row of #4278's census table that is a request", s.text, s.function))
		}
	}
	if requests == 0 {
		t.Fatalf("the census of %s at %s printed no REQ line, so it matched nothing", prefix, census4278Commit)
	}

	// Direction (a): each row that names a request covers a REQ line of this tree.
	for _, row := range rows {
		coveredBy := func(kind, callee string) int {
			n := 0
			for _, s := range sites {
				if (kind == "" || s.kind == kind) && (callee == "" || s.callee == callee) && row.covers(s.file, s.line, s.function) {
					n++
				}
			}
			return n
		}
		switch {
		case row.notARequest:
			t.Logf("row on line %d of the fixture is no request: %s", row.line, row.sites)
		case len(row.files) == 0:
			t.Logf("row on line %d of the fixture names test and load-test tools by directory, and no request: %s", row.line, row.sites)
		case covered[row] > 0:
			t.Logf("row on line %d of the fixture covers %d REQ lines: %s", row.line, covered[row], row.sites)
		case row.publishRequest && coveredBy("LOCAL", "nats.Conn.PublishRequest") > 0:
			t.Logf("row on line %d of the fixture is a PublishRequest, and covers %d LOCAL nats.Conn.PublishRequest lines: %s", row.line, coveredBy("LOCAL", "nats.Conn.PublishRequest"), row.sites)
		case row.elsewhere != "" && coveredBy("", "") == 0:
			var gone []string
			for file := range row.files {
				if _, err := os.Lstat(filepath.Join(tree, filepath.FromSlash(file))); errors.Is(err, fs.ErrNotExist) {
					gone = append(gone, file)
				}
			}
			slices.Sort(gone)
			t.Logf("row on line %d describes %s's tree, not %s's: at %s its files hold no nats.go call where it names one (files not in the tree: %q): %s", row.line, row.elsewhere, census4278Commit, census4278Commit, gone, row.sites)
		case row.elsewhere != "":
			problems = append(problems, fmt.Sprintf("the row on line %d of #4278's census table names a request, marked at %s, and at %s its files hold %d nats.go calls where it names one, none of them a REQ line: %s", row.line, row.elsewhere, census4278Commit, coveredBy("", ""), row.sites))
		default:
			problems = append(problems, fmt.Sprintf("the row on line %d of #4278's census table names a request, and the census of %s prints no REQ line in it: %s", row.line, census4278Commit, row.sites))
		}
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

// censusSite is one REQ, LOCAL or VALUE line of the census, with the named function that holds it;
// prefix is its extra first field, TEST or LEFTOUT, "" for none.
type censusSite struct {
	text, prefix, kind, file string
	line                     int
	callee, function         string
}

// censusSites are the REQ, LOCAL and VALUE lines of the census of root, each with the named
// function that holds it, as census -callers names it; it fails the test unless the census exits 0.
func censusSites(t *testing.T, root string) []censusSite {
	t.Helper()
	return sitesOf(t, root, censusLines(t, root))
}

// sitesOf are the REQ, LOCAL and VALUE lines of lines, the census of root, TEST and LEFTOUT ones
// among them, each with the named function of root's file that holds it.
func sitesOf(t *testing.T, root string, lines []string) []censusSite {
	t.Helper()
	var sites []censusSite
	functions := map[string][]*ast.FuncDecl{}
	fset := token.NewFileSet()
	for _, line := range lines {
		fields := strings.Fields(line)
		prefix := ""
		if len(fields) == 4 && (fields[0] == "TEST" || fields[0] == "LEFTOUT") {
			prefix, fields = fields[0], fields[1:]
		}
		if len(fields) != 3 || fields[0] != "REQ" && fields[0] != "LOCAL" && fields[0] != "VALUE" {
			continue
		}
		file, number, _ := strings.Cut(fields[1], ":")
		at, err := strconv.Atoi(number)
		if err != nil {
			t.Fatalf("the census printed %q, with no line number", line)
		}
		if _, ok := functions[file]; !ok {
			parsed, err := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(file)), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			functions[file] = []*ast.FuncDecl{}
			for _, decl := range parsed.Decls {
				if decl, ok := decl.(*ast.FuncDecl); ok {
					functions[file] = append(functions[file], decl)
				}
			}
		}
		function := "init"
		for _, decl := range functions[file] {
			if fset.Position(decl.Pos()).Line <= at && at <= fset.Position(decl.End()).Line {
				function = declName(decl)
			}
		}
		sites = append(sites, censusSite{text: line, prefix: prefix, kind: fields[0], file: file, line: at, callee: fields[2], function: function})
	}
	return sites
}

// censusRow is one row of #4278's census table, as TestTheCensusFindsEachRequestSiteOf4278sTable's
// rule reads it.
type censusRow struct {
	line        int
	sites       string
	notARequest bool
	// publishRequest is whether its request is a PublishRequest, and elsewhere the commit or pull
	// request its first cell marks its call site at ("at 5f4bc14267", "#4807"), "" for none.
	publishRequest bool
	elsewhere      string
	files          map[string]*censusFile
	dirs           []string
}

// censusFile is what a row names of one file: its lines, as ranges, and its functions.
type censusFile struct {
	lines     [][2]int
	functions []string
}

func (r *censusRow) covers(file string, line int, function string) bool {
	for _, dir := range r.dirs {
		if strings.HasPrefix(file, dir+"/") {
			return true
		}
	}
	named := r.files[file]
	if named == nil {
		return false
	}
	if len(named.lines) == 0 && len(named.functions) == 0 {
		return true
	}
	for _, span := range named.lines {
		if span[0] <= line && line <= span[1] {
			return true
		}
	}
	_, method, _ := strings.Cut(function, ".")
	for _, name := range named.functions {
		if name == function || !strings.Contains(name, ".") && name == method {
			return true
		}
	}
	return false
}

// census4278Rows are the rows of the census table of the fixture at name: the table under its
// heading "### Census".
func census4278Rows(t *testing.T, name string) []*censusRow {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	start := slices.Index(lines, "### Census")
	if start < 0 {
		t.Fatalf("%s has no heading ### Census", name)
	}
	var rows []*censusRow
	for i := start + 1; i < len(lines); i++ {
		text := lines[i]
		if !strings.HasPrefix(text, "|") {
			if len(rows) > 0 {
				break
			}
			continue
		}
		cells := strings.Split(strings.Trim(text, "|"), "|")
		if len(cells) != 4 {
			t.Fatalf("line %d of %s is a row of %d cells, where the table has 4", i+1, name, len(cells))
		}
		if strings.HasPrefix(strings.TrimSpace(cells[0]), "Call site") || strings.Trim(cells[0], "- ") == "" {
			continue
		}
		row := &censusRow{line: i + 1, sites: strings.TrimSpace(cells[0]), files: map[string]*censusFile{}}
		last := strings.TrimSpace(cells[3])
		if end := strings.IndexAny(last, ";("); end >= 0 {
			last = strings.TrimSpace(last[:end])
		}
		row.notARequest = last == "a dial, not a request" || last == "sends nothing"
		row.publishRequest = strings.Contains(cells[1], "`PublishRequest`") || strings.Contains(cells[1], "pull")
		if mark := elsewhereMark.FindStringSubmatch(cells[0]); mark != nil {
			if commit, ok := strings.CutPrefix(mark[1], "at "); !ok {
				row.elsewhere = mark[1]
			} else if !strings.HasPrefix(commit, census4278Commit) && !strings.HasPrefix(census4278Commit, commit) {
				row.elsewhere = commit
			}
		}
		file := row.readSites(cells[0])
		for _, cell := range cells[1:] {
			for rest := cell; file != nil; {
				i := strings.Index(rest, "at :")
				if i < 0 {
					break
				}
				spans, after := lineSpans(rest[i+len("at :"):])
				file.lines = append(file.lines, spans...)
				rest = after
			}
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		t.Fatalf("%s has no row under ### Census", name)
	}
	return rows
}

// readSites reads a row's first cell into its files and directories, and returns the last file it
// names.
func (r *censusRow) readSites(cell string) *censusFile {
	var file *censusFile
	dir := ""
	for i := 0; i < len(cell); {
		switch c := cell[i]; {
		case c == '`':
			end := strings.IndexByte(cell[i+1:], '`')
			if end < 0 {
				return file
			}
			if file != nil {
				file.functions = append(file.functions, cell[i+1:i+1+end])
			}
			i += end + 2
		case c == ':' && i+1 < len(cell) && isDigit(cell[i+1]):
			spans, rest := lineSpans(cell[i+1:])
			if file != nil {
				file.lines = append(file.lines, spans...)
			}
			i = len(cell) - len(rest)
		case isPathByte(c):
			j := i
			for j < len(cell) && isPathByte(cell[j]) {
				j++
			}
			word := cell[i:j]
			i = j
			switch {
			case strings.HasSuffix(word, ".go"):
				name := word
				if !strings.Contains(word, "/") && dir != "" {
					name = dir + "/" + word
				}
				if file = r.files[name]; file == nil {
					file = &censusFile{}
					r.files[name] = file
				}
				dir = path.Dir(name)
			case strings.Contains(word, "/"):
				r.dirs = append(r.dirs, strings.TrimSuffix(strings.TrimSuffix(word, "*"), "/"))
				file = nil
			}
		default:
			i++
		}
	}
	return file
}

// lineSpans reads a list of lines and ranges from the start of s ("436, 646, 665-676"), and
// returns them with the rest of s.
func lineSpans(s string) ([][2]int, string) {
	var spans [][2]int
	for {
		first, rest := leadingNumber(s)
		if rest == s {
			return spans, s
		}
		last := first
		if strings.HasPrefix(rest, "-") {
			if n, after := leadingNumber(rest[1:]); after != rest[1:] {
				last, rest = n, after
			}
		}
		spans = append(spans, [2]int{first, last})
		s = rest
		if after, ok := strings.CutPrefix(s, ", "); ok && after != "" && isDigit(after[0]) {
			s = after
			continue
		}
		return spans, s
	}
}

func leadingNumber(s string) (int, string) {
	end := 0
	for end < len(s) && isDigit(s[end]) {
		end++
	}
	n, _ := strconv.Atoi(s[:end])
	return n, s[end:]
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

func isPathByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || isDigit(c) || strings.IndexByte("_./*-", c) >= 0
}
