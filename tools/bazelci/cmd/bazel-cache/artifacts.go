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

	"github.com/sjawhar/legion/tools/bazelci/execlog"
	"github.com/sjawhar/legion/tools/bazelci/github"
)

// The upload's bounds on what a run's artifacts bring, each refused and named at its bound: a
// blob over maxBlobBytes; a cache artifact's invocation-id.txt over maxInvocationIDBytes; every
// blob and pass of a run whose cache archives (as GitHub lists them) or whose entries and blobs of
// up to maxBlobBytes each (as the archives' headers give them) pass maxRunBlobBytes; and a results
// artifact whose archive, or whose files, pass maxResultsBytes, or that holds more than
// maxResultsFiles files. The upload reads resultsAtOnce results artifacts at once and removes each
// once judged, so the results take at most resultsAtOnce times twice maxResultsBytes of the
// runner's disk, and the cache payloads at most maxRunBlobBytes, and maxInvocationIDBytes for each
// invocation, beside one archive.
const (
	maxBlobBytes    = 2 << 30
	maxRunBlobBytes = 20 << 30
	maxResultsBytes = 2 << 30
	maxResultsFiles = 50_000
	resultsAtOnce   = 4
	// maxInvocationIDBytes bounds invocation-id.txt, a Bazel UUID and its newline: 37 bytes.
	maxInvocationIDBytes = 64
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
	// maxBytes and maxFiles bound the bytes and the count of the files the archive writes, by its
	// headers, before it writes any; 0 bounds nothing.
	maxBytes uint64
	maxFiles int
}

// extract writes the regular files of the zip archive src under dst, each with mode 0644, so no
// file of an artifact is executable, and answers the members it skipped. It refuses a member whose
// name leaves dst, a symlink, a member longer than its header says, and an archive whose headers
// pass the extraction's bounds: an artifact is data that a run's own code made. A directory member
// makes nothing, since each file's directories are made as it is written, so the archive makes no
// file or directory before its bounds hold.
func extract(src, dst string, x extraction) ([]string, error) {
	r, err := zip.OpenReader(src)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var skipped []string
	// member is one regular file to write, and its path under dst.
	type member struct {
		f   *zip.File
		rel string
	}
	var write []member
	var total uint64
	for _, f := range r.File {
		name := f.Name
		clean := path.Clean(name)
		rel := filepath.FromSlash(clean)
		if strings.Contains(name, `\`) || !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("the archive's member %q leaves the artifact", name)
		}
		mode := f.Mode()
		switch {
		case mode.IsDir() || strings.HasSuffix(name, "/"):
			continue
		case !mode.IsRegular():
			return nil, fmt.Errorf("the archive's member %q is no regular file (%s)", name, mode)
		}
		size := f.UncompressedSize64
		if x.skip != nil {
			if why := x.skip(clean, size); why != "" {
				skipped = append(skipped, why)
				continue
			}
		}
		write = append(write, member{f, rel})
		switch {
		case x.maxFiles > 0 && len(write) > x.maxFiles:
			return nil, fmt.Errorf("the archive holds more than the %d files an artifact may hold", x.maxFiles)
		// total stays within maxBytes, so maxBytes-total does not wrap, and neither does the sum.
		case x.maxBytes > 0 && size > x.maxBytes-total:
			return nil, fmt.Errorf("the archive's files hold more than the %d bytes an artifact may hold", x.maxBytes)
		}
		total += size
	}
	for _, m := range write {
		// The first loop's check again, on the path the file is written at: CodeQL's zip-slip query
		// loses that check where the path goes through the member slice, and takes this one as the
		// write's guard.
		if !filepath.IsLocal(m.rel) {
			return nil, fmt.Errorf("the archive's member %q leaves the artifact", m.f.Name)
		}
		if err := extractFile(m.f, filepath.Join(dst, m.rel)); err != nil {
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

// payloadMember says the member name, cleaned, is one of a cache artifact's action-cache entries
// or blobs (bazel-new/ac/ and bazel-new/cas/), the members the upload takes from it.
func payloadMember(name string) bool {
	return strings.HasPrefix(name, "bazel-new/ac/") || strings.HasPrefix(name, "bazel-new/cas/")
}

// payloadSkip says why the upload does not write the member of a cache artifact with this name,
// cleaned, and the size its header gives, and is "" for one it writes: it writes the entries and
// blobs (payloadMember) of up to maxBlobBytes each, and an invocation-id.txt of up to
// maxInvocationIDBytes, which it reads whole.
func payloadSkip(name string, size uint64) string {
	switch {
	case name == "invocation-id.txt":
		if size > maxInvocationIDBytes {
			return fmt.Sprintf("refused invocation-id.txt: %d bytes, over the %d it may hold", size, maxInvocationIDBytes)
		}
	case !payloadMember(name):
		return "ignored " + name
	case size > maxBlobBytes:
		return fmt.Sprintf("refused the blob %s: %d bytes, over the %d one blob may hold", path.Base(name), size, maxBlobBytes)
	}
	return ""
}

// payloadBytes is the sum of the sizes the zip archive's headers give the action-cache entries and
// the blobs a cache artifact holds that the upload writes (payloadMember and payloadSkip). over
// says the sum passed room: it stops at the member that passed it, so no header's size wraps the
// sum.
func payloadBytes(src string, room uint64) (sum uint64, over bool, err error) {
	r, err := zip.OpenReader(src)
	if err != nil {
		return 0, false, err
	}
	defer r.Close()
	for _, f := range r.File {
		name, size := path.Clean(f.Name), f.UncompressedSize64
		if !f.Mode().IsRegular() || !payloadMember(name) || payloadSkip(name, size) != "" {
			continue
		}
		// sum stays within room, so room-sum does not wrap.
		if size > room-sum {
			return sum, true, nil
		}
		sum += size
	}
	return sum, false, nil
}

var errNoEntry = errors.New("no such entry in the cache payload")

// payload is one extracted cache artifact: bazel-new/ac/<xx>/<hash> and bazel-new/cas/<xx>/<hash>,
// as Bazel's disk cache lays them out.
type payload struct {
	dir string
}

// path is the file of the entry or blob hash, which must be a lower-case hex SHA-256, so a name
// a run gave reaches no path outside the payload.
func (p payload) path(kind, hash string) (string, error) {
	if !execlog.IsSHA256Hex(hash) {
		return "", errNoEntry
	}
	file := filepath.Join(p.dir, "bazel-new", kind, hash[:2], hash)
	st, err := os.Lstat(file)
	if err != nil || !st.Mode().IsRegular() {
		return "", errNoEntry
	}
	return file, nil
}
