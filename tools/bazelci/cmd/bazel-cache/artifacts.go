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
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/execlog"
	"github.com/sjawhar/legion/tools/bazelci/github"
)

// An artifact is refused at each bound, before extraction creates anything. Each artifact is one
// job attempt's archive, read once whatever number of invocations it holds, and each bound is
// charged once for the archive. Results have byte and file/directory bounds for each archive;
// cache payloads share byte and file/directory bounds across the run. The same count bounds also
// cap archive members, and 256 central-directory bytes per member allowed cap their metadata,
// before archive/zip builds its directory index (openArchive). Results are read resultsAtOnce at
// a time and removed once judged; payloads stay until upload ends, beside at most one cache
// archive. Each invocation's invocation-id.txt has its own small byte bound, and each blob its own.
const (
	maxBlobBytes       = 2 << 30
	maxRunBlobBytes    = 20 << 30
	maxRunPayloadFiles = 1_000_000
	maxResultsBytes    = 2 << 30
	maxResultsFiles    = 50_000
	resultsAtOnce      = 4
	// maxInvocationIDBytes bounds invocation-id.txt, a Bazel UUID and its newline: 37 bytes.
	maxInvocationIDBytes = 64
)

// pair is one job attempt's two artifacts of the selected attempt (github.ResultsPrefix and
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
	// problems are the artifacts the upload refuses: a malformed name, one of another attempt,
	// an orphan cache payload, an expired one.
	problems []string
}

// selectAttempt pairs the members of attempt, whose run went from start to end. A member belongs
// to the attempt only where its name says the attempt and GitHub made it within that window: one
// that has either and not the other is refused, so a later attempt can supply neither member.
// An artifact with a known family prefix but no valid job-attempt suffix is refused, not ignored.
func selectAttempt(artifacts []github.Artifact, run int64, attempt int, start, end time.Time) selection {
	var sel selection
	results := map[string]github.Member{}
	caches := map[string]github.Member{}
	for _, a := range artifacts {
		for _, family := range []string{github.ResultsPrefix, github.CachePrefix} {
			if !strings.HasPrefix(a.Name, family) {
				continue
			}
			sel.any = true
			m, ok := github.ParseMember(a, family)
			if !ok {
				sel.problems = append(sel.problems, fmt.Sprintf("artifact %s (%d) has an invalid job-attempt suffix. Expected %s<job>-<attempt>, with a positive decimal attempt. Nothing of it is uploaded", a.Name, a.ID, family))
				continue
			}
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
	// skip says whether a member is left out, with a non-empty refusal only where it must be
	// logged; nil writes every member.
	skip func(name string, size uint64) (skip bool, refusal string)
	// maxBytes bounds file bytes; maxFiles bounds distinct files and directories, including dst.
	// maxFiles also bounds archive members before their directory index is read. 0 bounds nothing.
	maxBytes uint64
	maxFiles int
}

// isLocal recognizes failures opening the uploader's own archive and environment I/O causes,
// including those joined with a content refusal. Archive-controlled member paths and offsets can
// also produce PathErrors; their errno, not their wrapper, decides whether the upload must retry.
func isLocal(err error) bool {
	var openErr *archiveOpenError
	if errors.As(err, &openErr) {
		return true
	}
	return errors.Is(err, syscall.ENOSPC) ||
		errors.Is(err, syscall.EDQUOT) ||
		errors.Is(err, syscall.EIO) ||
		errors.Is(err, syscall.EROFS) ||
		errors.Is(err, syscall.EMFILE) ||
		errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ENOMEM) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.EPERM)
}

// extract writes the regular files of the zip archive src under dst, each with mode 0644, so no
// file of an artifact is executable, and answers the members it refused. It refuses a member whose
// name leaves dst, a symlink, a member longer than its header says, and an archive whose headers
// pass the extraction's bounds: an artifact is data that a run's own code made. A directory member
// makes nothing, since each file's directories are made as it is written, so the archive makes no
// file or directory before its bounds hold. Callers use isLocal to distinguish environment
// failures from content refusals.
func extract(src, dst string, x extraction) ([]string, error) {
	r, in, err := openArchive(src, x.maxFiles)
	if err != nil {
		return nil, err
	}
	refusals, err := extractFrom(r, dst, x)
	return refusals, errors.Join(err, in.Close())
}

// extractFrom checks and extracts an archive whose caller owns the reader's lifetime.
func extractFrom(r *zip.Reader, dst string, x extraction) ([]string, error) {
	var refusals []string
	// member is one regular file to write, and its path under dst.
	type member struct {
		f   *zip.File
		rel string
	}
	var write []member
	var total uint64
	created := make(archivePaths)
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
			if skip, refusal := x.skip(clean, size); skip {
				if refusal != "" {
					refusals = append(refusals, refusal)
				}
				continue
			}
		}
		write = append(write, member{f, rel})
		switch {
		case x.maxFiles > 0 && created.add(clean) > x.maxFiles:
			return nil, fmt.Errorf("the archive needs more than the %d files and directories an artifact may create", x.maxFiles)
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
	return refusals, nil
}

// archivePaths counts distinct files and their parent directories, including the extraction root.
// Once a path is known, its parents are known too. No filesystem operation is needed for the count.
type archivePaths map[string]struct{}

func (p archivePaths) add(name string) int {
	for {
		if _, exists := p[name]; exists {
			break
		}
		p[name] = struct{}{}
		if name == "." {
			break
		}
		name = path.Dir(name)
	}
	return len(p)
}

// createArtifactFile is the output I/O boundary used to exercise write and close failures.
var createArtifactFile = func(dst string) (io.WriteCloser, error) {
	return os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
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
	out, err := createArtifactFile(dst)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(in, int64(f.UncompressedSize64)+1))
	err = errors.Join(err, out.Close())
	if err != nil {
		return err
	}
	if uint64(n) != f.UncompressedSize64 {
		return fmt.Errorf("the archive's member %q holds %d bytes, and its header says %d", f.Name, n, f.UncompressedSize64)
	}
	return nil
}

// requestRecord is the job's record of its bucket requests at the results artifact's root, which
// the reading of the cache's cost reads; the upload reads none of it.
const requestRecord = "s3-requests.jsonl"

// invocationMember splits a cleaned member name of a job's artifact into its invocation's
// directory and the path inside it; a member at the archive's root has neither.
func invocationMember(name string) (invocation, rest string, ok bool) {
	invocation, rest, ok = strings.Cut(name, "/")
	return invocation, rest, ok && invocation != "" && invocation != "." && invocation != ".." && rest != ""
}

// payloadMember recognizes exactly the object paths payload.path reads: lower-case SHA-256 names
// under their first two hex digits, in one of Bazel's two cache directories of an invocation.
func payloadMember(name string) bool {
	_, rest, ok := invocationMember(name)
	if !ok {
		return false
	}
	if rest, ok = strings.CutPrefix(rest, "bazel-new/"); !ok {
		return false
	}
	kind, rest, ok := strings.Cut(rest, "/")
	if !ok || (kind != "ac" && kind != "cas") || len(rest) != 2+1+64 {
		return false
	}
	hash := rest[3:]
	return rest[2] == '/' && rest[:2] == hash[:2] && execlog.IsSHA256Hex(hash)
}

// invocationIDMember recognizes an invocation's invocation-id.txt.
func invocationIDMember(name string) bool {
	_, rest, ok := invocationMember(name)
	return ok && rest == "invocation-id.txt"
}

// payloadSkip says whether the upload leaves out the cache member with this cleaned name and
// header size, with a refusal to log only for one over its bound. It writes entries and blobs
// (payloadMember) of up to maxBlobBytes each, and each invocation's invocation-id.txt of up to
// maxInvocationIDBytes, which it reads whole. Other members are skipped without a refusal.
func payloadSkip(name string, size uint64) (skip bool, refusal string) {
	switch {
	case invocationIDMember(name):
		if size > maxInvocationIDBytes {
			return true, fmt.Sprintf("refused %s: %d bytes, over the %d it may hold", name, size, maxInvocationIDBytes)
		}
	case !payloadMember(name):
		return true, ""
	case size > maxBlobBytes:
		return true, fmt.Sprintf("refused the blob %s: %d bytes, over the %d one blob may hold", path.Base(name), size, maxBlobBytes)
	}
	return false, ""
}

// payloadUsage counts extracted object bytes and distinct files and directories.
type payloadUsage struct {
	bytes uint64
	files int
}

func (u *payloadUsage) add(n payloadUsage) {
	u.bytes += n.bytes
	u.files += n.files
}

// payloadSize bounds what extraction of one job's cache archive would write against the run's
// remaining room. The byte total covers entries and blobs; the path count also covers each
// invocation-id.txt and directories. It stops at the first exceeded bound, so neither sum can
// wrap.
func payloadSize(r *zip.Reader, room payloadUsage) (payloadUsage, bool) {
	var used payloadUsage
	created := make(archivePaths)
	for _, f := range r.File {
		name, size := path.Clean(f.Name), f.UncompressedSize64
		if !f.Mode().IsRegular() || strings.HasSuffix(f.Name, "/") {
			continue
		}
		if skip, _ := payloadSkip(name, size); skip {
			continue
		}
		used.files = created.add(name)
		if used.files > room.files {
			return used, true
		}
		if payloadMember(name) {
			// used.bytes stays within room.bytes, so the subtraction cannot wrap.
			if size > room.bytes-used.bytes {
				return used, true
			}
			used.bytes += size
		}
	}
	return used, false
}

var errNoEntry = errors.New("no such entry in the cache payload")

// payload is one invocation's directory of an extracted cache artifact:
// bazel-new/ac/<xx>/<hash> and bazel-new/cas/<xx>/<hash>, as Bazel's disk cache lays them out.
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
