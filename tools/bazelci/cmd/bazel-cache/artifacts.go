package main

import (
	"archive/zip"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/github"
)

// The upload's bounds on what a run's cache artifacts bring (dispatch://INFRA-7803 plan, "The
// upload job"): a blob over maxBlobBytes is refused, and so is every blob and pass of a run whose
// blobs pass maxRunBlobBytes.
const (
	maxBlobBytes    = 2 << 30
	maxRunBlobBytes = 20 << 30
)

// pair is one invocation's two artifacts of the selected attempt (github.ResultsPrefix and
// github.CachePrefix): its results, and its cache payload where the attempt has one.
type pair struct {
	results github.Member
	cache   *github.Member
}

// selection is what an attempt's artifacts hold.
type selection struct {
	pairs []pair
	// any says the run has an artifact of either family, of any attempt.
	any bool
	// problems are the members the upload refuses: one of another attempt, an orphan cache
	// payload, an expired one.
	problems []string
}

// selectAttempt pairs the members of attempt, whose run went from start to end. A member belongs
// to the attempt only where its name says the attempt and GitHub made it within that window: one
// that has either and not the other is refused, so a later attempt can supply neither member.
func selectAttempt(artifacts []github.Artifact, run int64, attempt int, start, end time.Time) selection {
	var sel selection
	results := map[string]github.Member{}
	caches := map[string]github.Member{}
	for _, a := range artifacts {
		for _, family := range []string{github.ResultsPrefix, github.CachePrefix} {
			m, ok := github.ParseMember(a, family)
			if !ok {
				continue
			}
			sel.any = true
			inWindow := !a.CreatedAt.Before(start) && !a.CreatedAt.After(end)
			switch {
			case m.Attempt != attempt && !inWindow:
				continue
			case a.WorkflowRun.ID != 0 && a.WorkflowRun.ID != run:
				sel.problems = append(sel.problems, fmt.Sprintf("artifact %s (%d) is listed for run %d and names run %d", a.Name, a.ID, run, a.WorkflowRun.ID))
			case m.Attempt != attempt:
				sel.problems = append(sel.problems, fmt.Sprintf("artifact %s (%d) is named for attempt %d, and GitHub made it at %s, during attempt %d (%s to %s): it is no member of either", a.Name, a.ID, m.Attempt, github.Stamp(a.CreatedAt), attempt, github.Stamp(start), github.Stamp(end)))
			case !inWindow:
				sel.problems = append(sel.problems, fmt.Sprintf("artifact %s (%d) is named for attempt %d, and GitHub made it at %s, outside that attempt's run from %s to %s", a.Name, a.ID, attempt, github.Stamp(a.CreatedAt), github.Stamp(start), github.Stamp(end)))
			case a.Expired:
				sel.problems = append(sel.problems, fmt.Sprintf("artifact %s (%d) has expired", a.Name, a.ID))
			case family == github.ResultsPrefix:
				results[m.Suffix] = m
			default:
				caches[m.Suffix] = m
			}
		}
	}
	for suffix, m := range results {
		p := pair{results: m}
		if c, ok := caches[suffix]; ok {
			p.cache = &c
		}
		sel.pairs = append(sel.pairs, p)
	}
	for suffix, c := range caches {
		if _, ok := results[suffix]; !ok {
			sel.problems = append(sel.problems, fmt.Sprintf("the cache artifact %s (%d) has no results artifact %s%s: no entry of it is uploaded", c.Name, c.ID, github.ResultsPrefix, suffix))
		}
	}
	slices.SortFunc(sel.pairs, func(a, b pair) int { return cmp.Compare(a.results.Suffix, b.results.Suffix) })
	slices.Sort(sel.problems)
	return sel
}

// extraction bounds what one archive may write.
type extraction struct {
	// skip says a member is not written, and why; nil writes every member.
	skip func(name string, size uint64) string
}

// extract writes the regular files of the zip archive src under dst, each with mode 0644, so no
// file of an artifact is executable, and answers the members it skipped. It refuses a member whose
// name leaves dst, a symlink and a member longer than its header says: an artifact is data that a
// run's own code made.
func extract(src, dst string, x extraction) ([]string, error) {
	r, err := zip.OpenReader(src)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var skipped []string
	for _, f := range r.File {
		name := f.Name
		clean := path.Clean(name)
		if path.IsAbs(name) || strings.Contains(name, `\`) || clean == ".." || strings.HasPrefix(clean, "../") {
			return nil, fmt.Errorf("the archive's member %q leaves the artifact", name)
		}
		mode := f.Mode()
		switch {
		case mode.IsDir() || strings.HasSuffix(name, "/"):
			if err := os.MkdirAll(filepath.Join(dst, filepath.FromSlash(clean)), 0o755); err != nil {
				return nil, err
			}
			continue
		case !mode.IsRegular():
			return nil, fmt.Errorf("the archive's member %q is no regular file (%s)", name, mode)
		}
		if x.skip != nil {
			if why := x.skip(clean, f.UncompressedSize64); why != "" {
				skipped = append(skipped, why)
				continue
			}
		}
		if err := extractFile(f, filepath.Join(dst, filepath.FromSlash(clean))); err != nil {
			return nil, err
		}
	}
	return skipped, nil
}

func extractFile(f *zip.File, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(in, int64(f.UncompressedSize64)+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if uint64(n) != f.UncompressedSize64 {
		return fmt.Errorf("the archive's member %q holds %d bytes, and its header says %d", f.Name, n, f.UncompressedSize64)
	}
	return nil
}

// casBytes is the sum of the sizes the zip archive's headers give its blobs (bazel-new/cas/).
func casBytes(src string) (uint64, error) {
	r, err := zip.OpenReader(src)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	var total uint64
	for _, f := range r.File {
		if strings.HasPrefix(path.Clean(f.Name), "bazel-new/cas/") && f.Mode().IsRegular() {
			total += f.UncompressedSize64
		}
	}
	return total, nil
}

var errNoEntry = errors.New("no such entry in the cache payload")

// payload is one extracted cache artifact: bazel-new/ac/<xx>/<hash> and bazel-new/cas/<xx>/<hash>,
// as Bazel's disk cache lays them out.
type payload struct {
	dir string
}

func (p payload) path(kind, hash string) (string, error) {
	if len(hash) < 2 {
		return "", errNoEntry
	}
	file := filepath.Join(p.dir, "bazel-new", kind, hash[:2], hash)
	st, err := os.Lstat(file)
	if err != nil || !st.Mode().IsRegular() {
		return "", errNoEntry
	}
	return file, nil
}
