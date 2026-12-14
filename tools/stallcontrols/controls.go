package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// oldMain is the main whose conflict and base-read rules cybermonklabs/legion#6233 replaced.
const oldMain = "824cea7ea76f"

const (
	noticePath   = "packages/daemon/internal/workflow/conflict_notice.go"
	classifyPath = "packages/daemon/internal/classify/decisions.go"
	reviewPath   = "packages/daemon/internal/workflow/review.go"
	basePushPath = "packages/daemon/internal/workflow/base_push.go"
	batchesPath  = "packages/daemon/internal/daemon/merge_state_batches.go"
	outboxPath   = "packages/daemon/internal/daemon/conflict_notice.go"
	modelPath    = "tests/models/stall-notice"
	manifestPath = "tests/models/manifest.json"
	toolRowsPath = ".github/ci-tools.yaml"
)

// replay is a conformance replay and the daemon package that holds it.
type replay struct{ test, pkg string }

var replays = []replay{
	{"TestStallNoticeAgreesWithTheModel", "workflow"},
	{"TestStallNoticeDeliveryAgreesWithTheModel", "daemon"},
	{"TestStallNoticeReadsAgreeWithTheModel", "daemon"},
}

var controls = []string{"old-main", "old-policy", "notice-keyed-on-base", "conflict-defers-false", "notice-dropped-without-a-session"}

// plantedReplay is the replay that reads each planted fault: the engine's for a workflow rule, the
// delivery's for the outbox.
var plantedReplay = map[string]string{
	"notice-keyed-on-base":             "TestStallNoticeAgreesWithTheModel",
	"conflict-defers-false":            "TestStallNoticeAgreesWithTheModel",
	"notice-dropped-without-a-session": "TestStallNoticeDeliveryAgreesWithTheModel",
}

var modules = []string{"packages/daemon", "packages/envoy"}

// replayTimeout bounds one replay's go test.
const replayTimeout = 600 * time.Second

var modelState = regexp.MustCompile(`\bstate\s+\d+\b`)

// caught is each numbered model state the named test's failure printed, the counterexample's
// path first. A control is caught only by a failing named test with a numbered model state: a
// passing mutant is MISSED, and a build failure, a missing prerequisite or a failure with no
// model state is NORESULT.
func caught(name string, code int, output string) ([]string, error) {
	if code == 0 {
		return nil, errors.New("MISSED: the mutated daemon passed")
	}
	failed := false
	var states []string
	for _, line := range splitLines(output) {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var event struct {
			Action, Test, Output string
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return nil, err
		}
		if event.Test != name && !strings.HasPrefix(event.Test, name+"/") {
			continue
		}
		failed = failed || event.Action == "fail"
		if event.Action == "output" {
			for _, text := range splitLines(event.Output) {
				if modelState.MatchString(text) {
					states = append(states, event.Test+": "+strings.TrimSpace(text))
				}
			}
		}
	}
	if !failed {
		return nil, errors.New("NORESULT: the named test did not fail (build or runner failure)")
	}
	if len(states) == 0 {
		return nil, errors.New("NORESULT: the test failed without a numbered model state")
	}
	var distinct []string
	for _, state := range states {
		if !slices.Contains(distinct, state) {
			distinct = append(distinct, state)
		}
	}
	return distinct, nil
}

// verdict is the status and detail a result records of one replay's run: CAUGHT with its first
// five numbered model states, or FAIL with the reason it caught no fault.
func verdict(name string, code int, output string, timedOut bool) (string, []string) {
	if timedOut {
		return "FAIL", []string{"NORESULT: Go test timed out"}
	}
	states, err := caught(name, code, output)
	if err != nil {
		return "FAIL", []string{err.Error()}
	}
	return "CAUGHT", states[:min(5, len(states))]
}

func replaceOnce(text, before, after string) (string, error) {
	if strings.Count(text, before) != 1 {
		return "", fmt.Errorf("mutation anchor must occur exactly once: %q", before)
	}
	return strings.Replace(text, before, after, 1), nil
}

// mutate plants control's one fault in tree and answers its patch.
func mutate(tree, control string) (string, error) {
	var target string
	var change func(string) (string, error)
	switch control {
	case "notice-keyed-on-base":
		target = noticePath
		change = func(text string) (string, error) {
			text, err := replaceOnce(text, "state.Head != pr.HeadSHA", "state.Head != pr.BaseMoved")
			if err != nil {
				return "", err
			}
			return replaceOnce(text, "Head: notice.Head, Phase: at", "Head: pr.BaseMoved, Phase: at")
		}
	case "conflict-defers-false":
		target = classifyPath
		change = func(text string) (string, error) {
			return replaceOnce(text,
				"func ConflictDefersForRound(issue record.Issue) bool {\n\tat := record.StandsAt(issue)\n\treturn at == phase.Testing || at == phase.Reviewing\n}",
				"func ConflictDefersForRound(issue record.Issue) bool {\n\treturn false\n}")
		}
	case "notice-dropped-without-a-session":
		target = outboxPath
		change = dropHolderlessNotice
	default:
		return "", fmt.Errorf("unknown mutation %q", control)
	}
	return changeFile(tree, target, change)
}

// changeFile rewrites path under tree by change and answers its patch.
func changeFile(tree, path string, change func(string) (string, error)) (string, error) {
	file := filepath.Join(tree, filepath.FromSlash(path))
	before, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	after, err := change(string(before))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(file, []byte(after), 0o666); err != nil {
		return "", err
	}
	return unifiedDiff(string(before), after, path), nil
}

// functionBody is where the body of function name begins, after its opening brace, and ends, at
// the first closing brace in the first column after that.
func functionBody(text, name string) (int, int, error) {
	declaration := regexp.MustCompile(`(?m)^func (?:\([^\n]+\) )?` + regexp.QuoteMeta(name) + `\(`).FindStringIndex(text)
	if declaration == nil {
		return 0, 0, fmt.Errorf("no function %s", name)
	}
	open := strings.Index(text[declaration[0]:], "{")
	if open < 0 {
		return 0, 0, fmt.Errorf("no body of function %s", name)
	}
	start := declaration[0] + open + 1
	end := regexp.MustCompile(`(?m)^}`).FindStringIndex(text[start:])
	if end == nil {
		return 0, 0, fmt.Errorf("no end of function %s", name)
	}
	return start, start + end[0], nil
}

func withBody(text, name, body string) (string, error) {
	start, end, err := functionBody(text, name)
	if err != nil {
		return "", err
	}
	return text[:start] + body + text[end:], nil
}

// oldPolicy restores oldMain's conflict and base-read rules, not its obsolete schema or API, in
// tree, a copy of the current daemon, and answers the patch.
//
// oldMain's base-read gate lived in classify.MergeStateReadOwed. The same phase filter also gates
// queueBaseMergeStates, because that is the reads replay's direct scheduler boundary. oldMain had no
// tellConfirmedConflict or typed conflict delivery: suppressing the teller and ending holderless
// delivery restores that absence without fabricating the fields the replay observes.
func oldPolicy(root, tree string) (string, error) {
	oldClassify, err := git(root, "show", oldMain+":"+classifyPath)
	if err != nil {
		return "", err
	}
	old := string(oldClassify)
	start, end, err := functionBody(old, "ConflictNeedsMerge")
	if err != nil {
		return "", err
	}
	oldNeedsMerge := old[start:end]
	gate := regexp.MustCompile(`case MergeStateFactBasePush:\n\s*return ([^\n]+)`).FindStringSubmatch(old)
	if gate == nil {
		return "", errors.New("old-main no longer exposes its base-push read gate")
	}
	changes := []struct {
		path   string
		change func(string) (string, error)
	}{
		{classifyPath, func(text string) (string, error) {
			// Go allows ConflictNeedsMerge's current parameters the old body leaves unread.
			text, err := withBody(text, "ConflictNeedsMerge", oldNeedsMerge)
			if err != nil {
				return "", err
			}
			return withBody(text, "ConflictDefersForRound", "\n\treturn false\n")
		}},
		{reviewPath, func(text string) (string, error) {
			return text + "\n// ConformanceOldBaseRead is oldMain's base-push read gate on the current storage API, only in this scratch control.\n" +
				"func ConformanceOldBaseRead(ctx context.Context, records record.Store, tx pgx.Tx, repo string, number int) (bool, *record.Issue, error) {\n" +
				"\tpr, err := records.PullRequestRowByNumber(ctx, tx, repo, number)\n" +
				"\tif err != nil || pr == nil || pr.State != record.PullRequestOpen {\n\t\treturn false, nil, err\n\t}\n" +
				"\tissue, line, ok, err := StandingOfPullRequest(ctx, records, tx, *pr)\n" +
				"\tif err != nil || !ok || !record.InWorkflow(issue) {\n\t\treturn false, nil, err\n\t}\n" +
				"\treturn " + gate[1] + ", &issue, nil\n}\n", nil
		}},
		{basePushPath, func(text string) (string, error) {
			return replaceOnce(text, "e.mergeStateOwed(ctx, tx, own, causeMove)", "ConformanceOldBaseRead(ctx, e.store, tx, own.Repo, own.Number)")
		}},
		{noticePath, func(text string) (string, error) {
			start, _, err := functionBody(text, "tellConfirmedConflict")
			if err != nil {
				return "", err
			}
			// The unreachable body stays, so its imports and the current API declarations remain.
			return text[:start] + "\n\treturn nil // control: main had no confirmed-conflict teller\n" + text[start:], nil
		}},
		{batchesPath, func(text string) (string, error) {
			text, err := replaceOnce(text, "\"github.com/sjawhar/envoy/githubrate\"",
				"\"github.com/jackc/pgx/v5\"\n\n\t\"github.com/sjawhar/envoy/githubrate\"")
			if err != nil {
				return "", err
			}
			return replaceOnce(text,
				"requests := make([]baseRequest, len(reads))\n\tfor i, read := range reads {\n"+
					"\t\trequests[i] = baseRequest{pull: pullReadOf(read.Repo, read.Number), once: read.Once}\n\t}",
				"requests := make([]baseRequest, 0, len(reads))\n\tfor _, read := range reads {\n"+
					"\t\tvar eligible bool\n"+
					"\t\terr := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error {\n"+
					"\t\t\tvar err error\n"+
					"\t\t\teligible, _, err = workflow.ConformanceOldBaseRead(ctx, w.records, tx, read.Repo, read.Number)\n"+
					"\t\t\treturn err\n\t\t})\n"+
					"\t\tif err != nil {\n\t\t\tpanic(err)\n\t\t}\n"+
					"\t\tif eligible {\n\t\t\trequests = append(requests, baseRequest{pull: pullReadOf(read.Repo, read.Number), once: read.Once})\n\t\t}\n\t}")
		}},
		{outboxPath, dropHolderlessNotice},
	}
	var patches strings.Builder
	for _, c := range changes {
		patch, err := changeFile(tree, c.path, func(text string) (string, error) {
			after, err := c.change(text)
			if err == nil && after == text {
				err = fmt.Errorf("old-policy did not change %s", c.path)
			}
			return after, err
		})
		if err != nil {
			return "", err
		}
		patches.WriteString(patch)
	}
	return patches.String(), nil
}

// dropHolderlessNotice makes the outbox end a conflict notice that reached no live session, as
// oldMain did, where the current executor holds it for the role's return.
func dropHolderlessNotice(text string) (string, error) {
	text, err := replaceOnce(text, "\"github.com/sjawhar/legion/daemon/internal/intake\"",
		"\"github.com/sjawhar/legion/daemon/internal/intake\"\n\t\"github.com/sjawhar/legion/daemon/internal/notify\"")
	if err != nil {
		return "", err
	}
	if text, err = replaceOnce(text, "return r.deliverHeld(ctx, row,", "err := r.deliverHeld(ctx, row,"); err != nil {
		return "", err
	}
	start, end, err := functionBody(text, "conflictRoleMessage")
	if err != nil {
		return "", err
	}
	return withBody(text, "conflictRoleMessage", text[start:end]+
		"\tif errors.Is(err, notify.ErrNoHolder) {\n\t\treturn nil // control: a notice that reached no live session ends\n\t}\n\treturn err\n")
}

// git runs git in root and answers its standard output.
func git(root string, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func gitHead(root, revision string) (string, error) {
	out, err := git(root, "rev-parse", revision)
	return strings.TrimSpace(string(out)), err
}

// ignoredNames are the version-control and cache directories a copy leaves out.
var ignoredNames = []string{".git", ".jj", "__pycache__", ".lake"}

// copyPaths copies each path, a file or a directory under source, to the same place under target,
// leaving out ignoredNames and a path a copied directory already holds.
func copyPaths(source, target string, paths []string) error {
	sorted := slices.Clone(paths)
	for i := range sorted {
		sorted[i] = filepath.ToSlash(filepath.Clean(sorted[i]))
	}
	slices.SortFunc(sorted, func(a, b string) int {
		if depth := strings.Count(a, "/") - strings.Count(b, "/"); depth != 0 {
			return depth
		}
		return strings.Compare(a, b)
	})
	sorted = slices.Compact(sorted)
	var copied []string
	for _, name := range sorted {
		if slices.ContainsFunc(copied, func(parent string) bool { return name == parent || strings.HasPrefix(name, parent+"/") }) {
			continue
		}
		from, to := filepath.Join(source, filepath.FromSlash(name)), filepath.Join(target, filepath.FromSlash(name))
		if info, err := os.Stat(from); err == nil {
			if info.IsDir() {
				err = copyTree(from, to)
			} else {
				err = copyFile(from, to, info)
			}
			if err != nil {
				return err
			}
		}
		copied = append(copied, name)
	}
	return nil
}

func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if slices.Contains(ignoredNames, entry.Name()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(to, relative)
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir() && entry.Type()&fs.ModeSymlink != 0:
			return copyTree(path, destination)
		case info.IsDir():
			return os.MkdirAll(destination, 0o777)
		}
		return copyFile(path, destination, info)
	})
}

func copyFile(from, to string, info fs.FileInfo) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o777); err != nil {
		return err
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chtimes(to, info.ModTime(), info.ModTime())
}

// extractTar writes archive's directories, files and links under tree, refusing a member whose
// path or link target leaves tree.
func extractTar(archive io.Reader, tree string) error {
	reader := tar.NewReader(archive)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if !filepath.IsLocal(header.Name) {
			return fmt.Errorf("archive member %s leaves the tree", header.Name)
		}
		path := filepath.Join(tree, header.Name)
		switch header.Typeflag {
		case tar.TypeXGlobalHeader:
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o777); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
				return err
			}
			file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fs.FileMode(header.Mode).Perm()&^0o022)
			if err != nil {
				return err
			}
			if _, err := io.Copy(file, reader); err != nil {
				_ = file.Close()
				return err
			}
			if err := file.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if filepath.IsAbs(header.Linkname) || !filepath.IsLocal(filepath.Join(filepath.Dir(header.Name), header.Linkname)) {
				return fmt.Errorf("archive link %s leaves the tree", header.Name)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
				return err
			}
			if err := os.Symlink(header.Linkname, path); err != nil {
				return err
			}
		default:
			return fmt.Errorf("archive member %s is of an unexpected type %c", header.Name, header.Typeflag)
		}
	}
}

var goDirective = regexp.MustCompile(`(?m)^go\s+(\S+)`)

// goVersion is the Go version the go directive of the file at path names, nil for none.
func goVersion(path string) []int {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	found := goDirective.FindSubmatch(text)
	if found == nil {
		return nil
	}
	var version []int
	for _, part := range regexp.MustCompile(`\d+`).FindAll(found[1], -1) {
		n, err := strconv.Atoi(string(part))
		if err != nil {
			return nil
		}
		version = append(version, n)
	}
	return version
}

// goWorkspace is the text of a go.work that uses modules, at the highest Go version the
// repository's go.work and the go.mod of each module under base name. packages/daemon replaces
// ../envoy, so its tests build in a workspace of both, with go.work.sum beside it.
func goWorkspace(root string, modules []string, base string) string {
	newest := goVersion(filepath.Join(root, "go.work"))
	for _, module := range modules {
		if version := goVersion(filepath.Join(base, module, "go.mod")); slices.Compare(version, newest) > 0 {
			newest = version
		}
	}
	if len(newest) == 0 {
		newest = []int{1, 21}
	}
	parts := make([]string, len(newest))
	for i, n := range newest {
		parts[i] = strconv.Itoa(n)
	}
	lines := []string{"go " + strings.Join(parts, "."), "", "use ("}
	for _, module := range modules {
		lines = append(lines, "\t./"+module)
	}
	return strings.Join(append(lines, ")", ""), "\n")
}

// prepare copies what control's replays build from into tree, plants its fault and answers the
// patch.
func prepare(root, tree, control string) (string, error) {
	if control == "old-main" {
		archive, err := git(root, append([]string{"archive", "--format=tar", oldMain}, modules...)...)
		if err != nil {
			return "", err
		}
		if err := extractTar(bytes.NewReader(archive), tree); err != nil {
			return "", err
		}
		// Replay adapters and their model are the treatment instrument, not old daemon code.
		support := []string{"packages/daemon/internal/testmodels", "packages/envoy/modelreplay",
			"packages/daemon/internal/workflow/stall_probe_catalogue_test.go"}
		for _, pkg := range []string{"workflow", "daemon"} {
			found, err := filepath.Glob(filepath.Join(root, "packages", "daemon", "internal", pkg, "stall_model*_test.go"))
			if err != nil {
				return "", err
			}
			for _, path := range found {
				relative, err := filepath.Rel(root, path)
				if err != nil {
					return "", err
				}
				support = append(support, relative)
			}
		}
		if err := copyPaths(root, tree, support); err != nil {
			return "", err
		}
	} else if err := copyPaths(root, tree, modules); err != nil {
		return "", err
	}
	if err := copyPaths(root, tree, []string{modelPath, manifestPath, toolRowsPath}); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(tree, "go.work"), []byte(goWorkspace(root, modules, tree)), 0o666); err != nil {
		return "", err
	}
	if info, err := os.Stat(filepath.Join(root, "go.work.sum")); err == nil {
		if err := copyFile(filepath.Join(root, "go.work.sum"), filepath.Join(tree, "go.work.sum"), info); err != nil {
			return "", err
		}
	}
	switch control {
	case "old-main":
		return "", nil
	case "old-policy":
		return oldPolicy(root, tree)
	}
	return mutate(tree, control)
}

// result is the verdict of one replay under one control, as name.result.json records it.
type result struct {
	Control    string   `json:"control"`
	Test       string   `json:"test"`
	SourceHead string   `json:"source_head"`
	DaemonHead string   `json:"daemon_head"`
	PolicyHead string   `json:"policy_head"`
	Command    []string `json:"command"`
	Cwd        string   `json:"cwd"`
	Depth      string   `json:"depth"`
	GOMAXPROCS string   `json:"GOMAXPROCS"`
	ExitCode   *int     `json:"exit_code"`
	Seconds    float64  `json:"seconds"`
	Status     string   `json:"status"`
	Detail     []string `json:"detail"`
	Output     string   `json:"output"`
}

func encodeJSON(value any, indent string) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", indent)
	err := encoder.Encode(value)
	return out.Bytes(), err
}

// runControl runs each of names, replays of replays, under control in a private copy of root,
// keeping in output, a new directory, the patch, each replay's Go JSON output and its verdict,
// and printing each verdict to log. It answers whether every replay caught the fault.
func runControl(root, control, output string, names []string, log io.Writer) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(output), 0o777); err != nil {
		return false, err
	}
	if err := os.Mkdir(output, 0o777); err != nil {
		return false, err
	}
	source, err := gitHead(root, "HEAD")
	if err != nil {
		return false, err
	}
	daemon := source
	if control == "old-main" {
		if daemon, err = gitHead(root, oldMain); err != nil {
			return false, err
		}
	}
	policy := daemon
	if control == "old-policy" {
		if policy, err = gitHead(root, oldMain); err != nil {
			return false, err
		}
	}
	tree, err := os.MkdirTemp("", "stall-conformance-")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(tree) }()
	patch, err := prepare(root, tree, control)
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(output, "mutation.patch"), []byte(patch), 0o666); err != nil {
		return false, err
	}
	env := append(os.Environ(), "MODELS_DEPTH=ci", "GOMAXPROCS=2", "GOWORK="+filepath.Join(tree, "go.work"))
	all := true
	for _, name := range names {
		pkg := replays[slices.IndexFunc(replays, func(r replay) bool { return r.test == name })].pkg
		// The test binary's deadline comes a minute before replayTimeout, so a replay whose code
		// never makes the reads the model owes gives up waiting for them (testwait) and fails at
		// its numbered state rather than being killed with no verdict.
		command := []string{"go", "test", "-count=1", "-p", "2", "-timeout", (replayTimeout - time.Minute).String(), "-json", "-run", "^" + name + "$", "./internal/" + pkg + "/"}
		started := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), replayTimeout)
		var text bytes.Buffer
		cmd := exec.CommandContext(ctx, command[0], command[1:]...)
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = filepath.Join(tree, "packages", "daemon"), env, &text, &text
		cmd.WaitDelay = 10 * time.Second
		runErr := cmd.Run()
		timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
		cancel()
		var exit *exec.ExitError
		if runErr != nil && !timedOut && !errors.As(runErr, &exit) {
			return false, runErr
		}
		seconds := math.Round(time.Since(started).Seconds()*1000) / 1000
		var code *int
		exitCode := -1
		if !timedOut {
			exitCode = cmd.ProcessState.ExitCode()
			code = &exitCode
		}
		status, detail := verdict(name, exitCode, text.String(), timedOut)
		jsonl := name + ".jsonl"
		if err := os.WriteFile(filepath.Join(output, jsonl), text.Bytes(), 0o666); err != nil {
			return false, err
		}
		r := result{Control: control, Test: name, SourceHead: source, DaemonHead: daemon, PolicyHead: policy,
			Command: command, Cwd: "packages/daemon", Depth: "ci", GOMAXPROCS: "2", ExitCode: code,
			Seconds: seconds, Status: status, Detail: detail, Output: jsonl}
		indented, err := encodeJSON(r, "  ")
		if err != nil {
			return false, err
		}
		if err := os.WriteFile(filepath.Join(output, name+".result.json"), indented, 0o666); err != nil {
			return false, err
		}
		line, err := encodeJSON(r, "")
		if err != nil {
			return false, err
		}
		if _, err := log.Write(line); err != nil {
			return false, err
		}
		all = all && status == "CAUGHT"
	}
	return all, nil
}

// splitLines splits text at each line break.
func splitLines(text string) []string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
