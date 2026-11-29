// Package replay runs the lint job's two stops, the census stop and the ShellCheck error gate, over
// the pull requests that merged into a branch in a window of time, so a stop's cost is measured
// before it is turned on.
package replay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/textout"
)

// emptyTree is Git's empty tree: check-attr with it as --source reads no .gitattributes of any
// commit, only the census file the replay hands it.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// Finding is one ShellCheck finding as the replay compares it.
type Finding struct {
	File    string
	Line    int
	Code    int
	Message string
}

// ShellCheck runs ShellCheck --norc --severity=error over files (paths relative to dir) and
// returns its findings.
type ShellCheck func(ctx context.Context, dir string, files []string) ([]Finding, error)

// Options is one replay.
type Options struct {
	Repo         string
	Ref          string // the branch whose first-parent commits are the merges; origin/main
	Since, Until time.Time
	Stops        []string // "census", "shellcheck"
	Census       []byte   // the head's .gitattributes
	ShellCheck   ShellCheck
	Temp         string
	Out          io.Writer
}

// Refusal is one pull request a stop refuses.
type Refusal struct {
	PullRequest int // 0 when the commit's subject names none
	Commit      string
	Paths       []string // the census stop: the added paths with no class
	Errors      []string // the ShellCheck stop: each new error, "path:line SCcode message"
	New         int
	Present     int // errors the parent's copy already held
}

// Result is what a replay read and refused.
type Result struct {
	Start             string
	Commits           int
	AddedPaths        int
	ShellFiles        int
	CensusRefused     []Refusal
	ShellCheckRefused []Refusal
}

type commit struct {
	sha, parent, subject string
	when                 time.Time
}

type change struct {
	status        byte
	path, oldPath string
	oldBlob, blob string // the parent's and the commit's blob ids (all zeros for none)
}

var prNumber = regexp.MustCompile(`\(#(\d+)\)\s*$`)

// Run replays the stops of opts.Stops and prints what it read and refused to opts.Out.
func Run(ctx context.Context, opts Options) (Result, error) {
	var res Result
	commits, err := windowCommits(ctx, opts)
	if err != nil {
		return res, err
	}
	if len(commits) == 0 {
		return res, fmt.Errorf("UNKNOWN: no first-parent commit of %s has a commit time from %s to %s", opts.Ref, opts.Since.Format(time.RFC3339), opts.Until.Format(time.RFC3339))
	}
	res.Commits = len(commits)
	res.Start = commits[0].parent
	if res.Start == "" {
		return res, fmt.Errorf("the window's oldest commit %s has no parent in this clone: a shallow history that does not reach the window's start", commits[0].sha)
	}
	if _, err := git(ctx, opts.Repo, nil, "cat-file", "-e", res.Start+"^{commit}"); err != nil {
		return res, fmt.Errorf("the window's start commit %s is not in this clone: a shallow history that does not reach it", res.Start)
	}
	startPaths, err := git(ctx, opts.Repo, nil, "ls-tree", "-r", "-z", "--name-only", res.Start)
	if err != nil {
		return res, err
	}
	present := map[string]bool{}
	for _, p := range strings.Split(string(startPaths), "\x00") {
		if p != "" {
			present[p] = true
		}
	}
	attrs := filepath.Join(opts.Temp, "census-at-start")
	if err := os.WriteFile(attrs, StartCensus(opts.Census, func(p string) bool { return present[p] }), 0o644); err != nil {
		return res, err
	}
	changes := make([][]change, len(commits))
	var added, written []string
	for i, c := range commits {
		changes[i], err = commitChanges(ctx, opts.Repo, c)
		if err != nil {
			return res, err
		}
		for _, ch := range changes[i] {
			if ch.status == 'A' || ch.status == 'R' {
				added = append(added, ch.path)
			}
			if ch.status != 'D' {
				written = append(written, ch.path)
			}
		}
	}
	classes, err := classify(ctx, opts.Repo, attrs, append(slices.Clone(added), written...))
	if err != nil {
		return res, err
	}
	res.AddedPaths = len(added)
	p := textout.Printer{W: opts.Out}
	p.Printf("window %s to %s, start commit %s, %d commits read\n", opts.Since.Format(time.RFC3339), opts.Until.Format(time.RFC3339), res.Start, res.Commits)
	if slices.Contains(opts.Stops, "census") {
		if res.AddedPaths == 0 {
			return res, errors.New("UNKNOWN: the window's commits add no path, so the census stop read nothing")
		}
		for i, c := range commits {
			var unclassified []string
			for _, ch := range changes[i] {
				if (ch.status == 'A' || ch.status == 'R') && classes[ch.path] == "" {
					unclassified = append(unclassified, ch.path)
				}
			}
			if len(unclassified) > 0 {
				res.CensusRefused = append(res.CensusRefused, Refusal{PullRequest: pr(c.subject), Commit: c.sha, Paths: unclassified})
			}
		}
		p.Printf("census stop: %d added or renamed paths classified, %d of %d pull requests refused\n", res.AddedPaths, len(res.CensusRefused), res.Commits)
		for _, r := range res.CensusRefused {
			p.Printf("  %s %s: %s\n", label(r), short(r.Commit), strings.Join(r.Paths, ", "))
		}
	}
	if slices.Contains(opts.Stops, "shellcheck") {
		if err := shellCheckStop(ctx, opts, commits, changes, classes, &res, &p); err != nil {
			return res, err
		}
	}
	if p.Err != nil {
		return res, fmt.Errorf("write replay: %w", p.Err)
	}
	return res, nil
}

// StartCensus is the census as it would have been at a window's start: a line whose pattern holds
// a "/" and none of "*", "?" and "[" names one path, and stays only if exists says that path was
// there; every other line stays, a literal pattern with no "/" too, since Git matches it at any
// depth.
func StartCensus(head []byte, exists func(path string) bool) []byte {
	var out bytes.Buffer
	for _, line := range strings.SplitAfter(string(head), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 && !strings.HasPrefix(fields[0], "#") {
			pattern := fields[0]
			if strings.Contains(pattern, "/") && !strings.ContainsAny(pattern, "*?[") && !exists(strings.TrimPrefix(pattern, "/")) {
				continue
			}
		}
		out.WriteString(line)
	}
	return out.Bytes()
}

func shellCheckStop(ctx context.Context, opts Options, commits []commit, changes [][]change, classes map[string]string, res *Result, p *textout.Printer) error {
	// One tree holds every copy the stop reads: <i>/new/<path> is the commit's copy and
	// <i>/old/<path> the parent's, so ShellCheck runs over all of them at once.
	root := filepath.Join(opts.Temp, "shellcheck")
	var files []string
	type pair struct{ newFile, oldFile, path string }
	type copyOf struct{ blob, file string }
	var copies []copyOf
	pairs := make([][]pair, len(commits))
	for i := range commits {
		for _, ch := range changes[i] {
			if ch.status == 'D' || classes[ch.path] != "shell" {
				continue
			}
			p := pair{newFile: fmt.Sprintf("%d/new/%s", i, ch.path), path: ch.path}
			copies = append(copies, copyOf{ch.blob, p.newFile})
			files = append(files, p.newFile)
			if ch.status == 'M' || ch.status == 'R' {
				old := ch.oldPath
				if old == "" {
					old = ch.path
				}
				p.oldFile = fmt.Sprintf("%d/old/%s", i, old)
				copies = append(copies, copyOf{ch.oldBlob, p.oldFile})
				files = append(files, p.oldFile)
			}
			pairs[i] = append(pairs[i], p)
			res.ShellFiles++
		}
	}
	if res.ShellFiles == 0 {
		return errors.New("UNKNOWN: the window's commits add or change no shell-class file, so the ShellCheck stop read nothing")
	}
	blobs := make([]string, 0, len(copies))
	for _, c := range copies {
		blobs = append(blobs, c.blob)
	}
	if err := backfill(ctx, opts.Repo, blobs); err != nil {
		return err
	}
	for _, c := range copies {
		if err := writeBlob(ctx, opts.Repo, c.blob, filepath.Join(root, filepath.FromSlash(c.file))); err != nil {
			return err
		}
	}
	findings, err := opts.ShellCheck(ctx, root, files)
	if err != nil {
		return err
	}
	byFile := map[string][]Finding{}
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}
	for i, c := range commits {
		r := Refusal{PullRequest: pr(c.subject), Commit: c.sha}
		for _, p := range pairs[i] {
			before := map[string]int{}
			for _, f := range byFile[p.oldFile] {
				before[findingKey(root, f)]++
			}
			for _, f := range byFile[p.newFile] {
				if k := findingKey(root, f); before[k] > 0 {
					before[k]--
					r.Present++
					continue
				}
				r.New++
				r.Errors = append(r.Errors, fmt.Sprintf("%s:%d SC%d %s", p.path, f.Line, f.Code, f.Message))
			}
		}
		if r.New > 0 {
			res.ShellCheckRefused = append(res.ShellCheckRefused, r)
		}
	}
	p.Printf("ShellCheck stop: %d shell files checked, %d of %d pull requests refused\n", res.ShellFiles, len(res.ShellCheckRefused), res.Commits)
	for _, r := range res.ShellCheckRefused {
		p.Printf("  %s %s: %d new, %d already present\n", label(r), short(r.Commit), r.New, r.Present)
		for _, e := range r.Errors {
			p.Printf("    %s\n", e)
		}
	}
	return nil
}

// findingKey is a finding's identity across the two copies of a file: its code, its message and
// the text of the line it flags, never the line's number.
func findingKey(root string, f Finding) string {
	text := ""
	if data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.File))); err == nil {
		lines := strings.Split(string(data), "\n")
		if f.Line >= 1 && f.Line <= len(lines) {
			text = strings.TrimSpace(lines[f.Line-1])
		}
	}
	return fmt.Sprintf("%d\x00%s\x00%s", f.Code, f.Message, text)
}

func windowCommits(ctx context.Context, opts Options) ([]commit, error) {
	// --since only bounds the walk; each commit's own time decides, a day of margin either side.
	out, err := git(ctx, opts.Repo, nil, "log", "--first-parent", "-z", "--format=%H%x1f%P%x1f%ct%x1f%s",
		"--since="+opts.Since.Add(-24*time.Hour).Format(time.RFC3339), opts.Ref)
	if err != nil {
		return nil, err
	}
	var commits []commit
	for _, rec := range strings.Split(string(out), "\x00") {
		rec = strings.TrimPrefix(rec, "\n")
		if rec == "" {
			continue
		}
		f := strings.SplitN(rec, "\x1f", 4)
		if len(f) != 4 {
			return nil, fmt.Errorf("git log: a record of %d fields: %q", len(f), rec)
		}
		secs, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			return nil, err
		}
		when := time.Unix(secs, 0).UTC()
		if when.Before(opts.Since) || !when.Before(opts.Until) {
			continue
		}
		parent, _, _ := strings.Cut(f[1], " ")
		commits = append(commits, commit{sha: f[0], parent: parent, subject: f[3], when: when})
	}
	slices.Reverse(commits)
	return commits, nil
}

func commitChanges(ctx context.Context, repo string, c commit) ([]change, error) {
	if c.parent == "" {
		return nil, fmt.Errorf("commit %s has no parent in this clone: a shallow history", c.sha)
	}
	out, err := git(ctx, repo, nil, "diff-tree", "-r", "-z", "-M", "--no-commit-id", "--raw", c.parent, c.sha)
	if err != nil {
		return nil, err
	}
	// Each record is ":<old mode> <new mode> <old blob> <new blob> <status>", then the path, and
	// for a rename or a copy the new path after the old one.
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	var changes []change
	for i := 0; i < len(fields) && fields[i] != ""; {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 || i+1 >= len(fields) {
			return nil, fmt.Errorf("git diff-tree --raw of %s: a record of another form: %q", c.sha, fields[i])
		}
		ch := change{status: meta[4][0], oldBlob: meta[2], blob: meta[3], path: fields[i+1]}
		i += 2
		if ch.status == 'R' || ch.status == 'C' {
			if i >= len(fields) {
				return nil, fmt.Errorf("git diff-tree --raw of %s: a rename with no new path", c.sha)
			}
			ch.oldPath, ch.path = ch.path, fields[i]
			i++
		}
		switch ch.status {
		case 'C':
			ch.status = 'A'
		case 'T':
			ch.status = 'M'
		}
		changes = append(changes, ch)
	}
	return changes, nil
}

// classify reads each path's class under the census file attrs alone.
func classify(ctx context.Context, repo, attrs string, paths []string) (map[string]string, error) {
	paths = slices.Compact(slices.Sorted(slices.Values(paths)))
	var stdin bytes.Buffer
	for _, p := range paths {
		stdin.WriteString(p)
		stdin.WriteByte(0)
	}
	out, err := git(ctx, repo, &stdin, "-c", "core.attributesFile="+attrs, "check-attr", "-z", "--stdin", "--source", emptyTree, census.Attribute)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	classes := map[string]string{}
	for i := 0; i+2 < len(fields); i += 3 {
		if v := fields[i+2]; v != "unspecified" {
			classes[fields[i]] = v
		}
	}
	return classes, nil
}

// backfill fetches, in one call, each blob of blobs a partial clone lacks, as Git's own lazy fetch
// would one at a time. A clone with no promisor remote holds every blob and fetches nothing.
func backfill(ctx context.Context, repo string, blobs []string) error {
	if out, err := git(ctx, repo, nil, "config", "--get", "remote.origin.promisor"); err != nil || strings.TrimSpace(string(out)) != "true" {
		return nil
	}
	var stdin bytes.Buffer
	for _, b := range slices.Compact(slices.Sorted(slices.Values(blobs))) {
		stdin.WriteString(b + "\n")
	}
	_, err := git(ctx, repo, &stdin, "fetch", "--no-tags", "--no-write-fetch-head", "--recurse-submodules=no", "--filter=blob:none", "--stdin", "origin")
	return err
}

func writeBlob(ctx context.Context, repo, blob, dst string) error {
	data, err := git(ctx, repo, nil, "cat-file", "blob", blob)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

func git(ctx context.Context, repo string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func pr(subject string) int {
	if m := prNumber.FindStringSubmatch(subject); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

func label(r Refusal) string {
	if r.PullRequest == 0 {
		return "(no pull request number)"
	}
	return fmt.Sprintf("#%d", r.PullRequest)
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
