// Package replay runs the two stops, the census stop (//.github/scripts:quality_class_census) and
// the ShellCheck error gate (//.github/scripts:shellcheck_changed), over the pull requests that
// merged into a branch in a window of time, so a stop's cost is measured before it is turned on.
package replay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/textout"
)

// ShellCheck runs the gate's ShellCheck, --norc --severity=error, over files (paths relative to
// dir), one process per file, and returns their findings. `quality replay` runs tools.ShellCheck,
// whose container runs one process for each file.
type ShellCheck func(ctx context.Context, dir string, files []string) ([]diag.Finding, error)

// The stop runs one ShellCheck process per file, as the gate (.github/scripts/shellcheck-changed.sh)
// does, since one process holds the memory of every file it read: shellCheckBatch files to a call
// of tools.ShellCheck (one container where docker is on PATH), and a file of shellCheckAloneBytes
// or more in a call of its own with no other call beside it, since one such file can take gigabytes
// alone. It runs shellCheckParallel calls at once.
const (
	shellCheckBatch      = 32
	shellCheckParallel   = 4
	shellCheckAloneBytes = 409600
)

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
	PullRequest int
	Commit      string
	Paths       []string
	Errors      []string // the ShellCheck stop: each new error, "path:line SCcode message"
	New         int
	Present     int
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
	if _, err := gitx.Run(ctx, opts.Repo, nil, "cat-file", "-e", res.Start+"^{commit}"); err != nil {
		return res, fmt.Errorf("the window's start commit %s is not in this clone: a shallow history that does not reach it", res.Start)
	}
	startPaths, err := gitx.Run(ctx, opts.Repo, nil, "ls-tree", "-r", "-z", "--name-only", res.Start)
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
	classes, err := census.ClassifyUnder(ctx, opts.Repo, attrs, append(slices.Clone(added), written...))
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
	// <i>/old/<path> the parent's, and ShellCheck reads each copy in a process of its own.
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
	findings, err := inBatches(ctx, opts.ShellCheck, root, files)
	if err != nil {
		return err
	}
	byFile := map[string][]diag.Finding{}
	for _, f := range findings {
		byFile[f.Path] = append(byFile[f.Path], f)
	}
	for i, c := range commits {
		r := Refusal{PullRequest: pr(c.subject), Commit: c.sha}
		for _, p := range pairs[i] {
			// Each copy's findings are named by the commit's path and anchored on their copy's
			// own line, so diag.Compare matches them as the report matches two sides.
			base, err := asPath(root, p.oldFile, p.path, byFile[p.oldFile])
			if err != nil {
				return err
			}
			head, err := asPath(root, p.newFile, p.path, byFile[p.newFile])
			if err != nil {
				return err
			}
			delta := diag.Compare(base, head, nil)
			r.Present += len(delta.Unchanged)
			r.New += len(delta.New)
			for _, f := range delta.New {
				r.Errors = append(r.Errors, fmt.Sprintf("%s:%d %s %s", f.Path, f.Line, f.Rule, f.Message))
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

// inBatches runs check over files: the files under shellCheckAloneBytes shellCheckBatch to a call,
// shellCheckParallel calls at once, then each larger file in a call of its own, one after another.
// It returns every call's findings, or every call's error.
func inBatches(ctx context.Context, check ShellCheck, dir string, files []string) ([]diag.Finding, error) {
	var small, large []string
	for _, f := range files {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil {
			return nil, err
		}
		if info.Size() >= shellCheckAloneBytes {
			large = append(large, f)
		} else {
			small = append(small, f)
		}
	}
	var (
		mu       sync.Mutex
		findings []diag.Finding
		errs     []error
		wg       sync.WaitGroup
		slots    = make(chan struct{}, shellCheckParallel)
	)
	call := func(batch []string) {
		found, err := check(ctx, dir, batch)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, err)
			return
		}
		findings = append(findings, found...)
	}
	for batch := range slices.Chunk(small, shellCheckBatch) {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			call(batch)
		}()
	}
	wg.Wait()
	for _, f := range large {
		call([]string{f})
	}
	return findings, errors.Join(errs...)
}

// asPath is the findings of one copy, the file copy under root, named by the repository path p,
// each anchored on its line of that copy. A copy that is "" (a commit's added file has no parent
// copy) holds no finding.
func asPath(root, copy, p string, findings []diag.Finding) ([]diag.Finding, error) {
	if copy == "" || len(findings) == 0 {
		return nil, nil
	}
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(copy)))
	if err != nil {
		return nil, err
	}
	out := make([]diag.Finding, len(findings))
	for i, f := range findings {
		f.Path, f.Anchor = p, diag.AnchorIn(content, f.Line)
		out[i] = f
	}
	return out, nil
}

func windowCommits(ctx context.Context, opts Options) ([]commit, error) {
	// --since only bounds the walk; each commit's own time decides, a day of margin either side.
	out, err := gitx.Run(ctx, opts.Repo, nil, "log", "--first-parent", "-z", "--format=%H%x1f%P%x1f%ct%x1f%s",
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
	out, err := gitx.Run(ctx, repo, nil, "diff-tree", "-r", "-z", "-M", "--no-commit-id", "--raw", c.parent, c.sha)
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

// backfill fetches, in one call, each blob of blobs a partial clone lacks, as Git's own lazy fetch
// would one at a time. A clone with no promisor remote holds every blob and fetches nothing.
func backfill(ctx context.Context, repo string, blobs []string) error {
	if out, err := gitx.Run(ctx, repo, nil, "config", "--get", "remote.origin.promisor"); err != nil || strings.TrimSpace(string(out)) != "true" {
		return nil
	}
	var stdin bytes.Buffer
	for _, b := range slices.Compact(slices.Sorted(slices.Values(blobs))) {
		stdin.WriteString(b + "\n")
	}
	_, err := gitx.Run(ctx, repo, &stdin, "fetch", "--no-tags", "--no-write-fetch-head", "--recurse-submodules=no", "--filter=blob:none", "--stdin", "origin")
	return err
}

func writeBlob(ctx context.Context, repo, blob, dst string) error {
	data, err := gitx.Run(ctx, repo, nil, "cat-file", "blob", blob)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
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
