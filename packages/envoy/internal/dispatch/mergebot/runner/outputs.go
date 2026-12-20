package runner

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// ArchiveName is the name of a run's archive among its outputs.
const ArchiveName = "archive.tar.zst"

// urlLifetime is how far ahead a signed archive URL expires, at most.
const urlLifetime = 30 * time.Minute

var (
	archiveDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// artifactName is a GitHub artifact name the published event may carry: none of the
	// characters GitHub refuses in one.
	artifactName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,200}$`)
	workflowRun  = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
)

// header is the first entry of each archive, and its sidecar in the spool: the run the archive
// belongs to.
type header struct {
	Run        string    `json:"run"`
	Repository string    `json:"repository"`
	Staging    string    `json:"staging"`
	Push       int       `json:"push"`
	SHA        string    `json:"sha"`
	Arch       string    `json:"arch"`
	Written    time.Time `json:"written"`
	Digest     string    `json:"digest"`
	Size       int64     `json:"size"`
}

func (r *Runner) spoolDir() string { return filepath.Join(r.s.Workdir, "spool") }

func (r *Runner) archivePath(digest string) string {
	return filepath.Join(r.spoolDir(), digest+".tar.zst")
}

func (r *Runner) headerPath(digest string) string { return filepath.Join(r.spoolDir(), digest+".json") }

// spoolBytes is what the spool holds: every archive and header in it, and the partial archive of
// a run in flight. Open removes what a stopped run left, so no leftover counts.
func (r *Runner) spoolBytes() (int64, error) {
	var total int64
	entries, err := os.ReadDir(r.spoolDir())
	if err != nil {
		return 0, err
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return 0, err
		}
		total += info.Size()
	}
	return total, nil
}

// removeLeftovers removes from the spool what a run the process stopped in left there: its
// partial archive (.archive-*), and the header outputs writes before it renames the archive into
// place, or that DropArchive's removal of the archive left behind. Open runs it before any run,
// so it removes nothing a run of this process is writing.
func (r *Runner) removeLeftovers() error {
	entries, err := os.ReadDir(r.spoolDir())
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		leftover := strings.HasPrefix(name, ".archive-")
		if digest, ok := strings.CutSuffix(name, ".json"); ok {
			_, err := os.Stat(r.archivePath(digest))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			leftover = err != nil
		}
		if !leftover {
			continue
		}
		if err := os.Remove(filepath.Join(r.spoolDir(), name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		slog.Warn("merge bot runner: a stopped run's leftover is removed from the spool", "file", name)
	}
	return nil
}

// reapiDigest is a file's REAPI digest, "<sha256 hex>/<size>".
func reapiDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)) + "/" + strconv.FormatInt(n, 10), nil
}

// readKeys sets each target's Key, the input key of its test spawns in the run's compact
// execution log, as `bazel-cache keys` reads it. A key it cannot read stays empty: such a target
// has no key to compare, and the run's verdict does not depend on it.
func (p *pass) readKeys(ctx context.Context) {
	log := filepath.Join(p.temp, "leg", "ordinary", "exec.log.zst")
	exit, stdout, detail := p.bazel(ctx, "keys", append(append([]string{"run"}, p.build()...), "//tools/bazelci/cmd/bazel-cache", "--", "keys", log)...)
	delete(p.exits, p.r.s.Arch+"/keys")
	keys := map[string]string{}
	if exit != 0 || json.Unmarshal(stdout, &keys) != nil {
		slog.Warn("merge bot runner: the run's input keys cannot be read", "run", p.req.Run, "exit", exit, "detail", detail)
		return
	}
	for i := range p.targets {
		p.targets[i].Key = keys[p.targets[i].Label]
	}
}

// outputs writes the run's archive to the spool and answers the digest of the archive and of each
// named output the run wrote. The archive holds, after its header, the run's complete output
// closure: its working directory (the step logs, the selection, the leg's build events, compact
// execution log and evidence files, the failed-target file) and each test's test.xml and test.log
// that its build events name, cached tests included.
func (p *pass) outputs() (map[string]string, error) {
	digests := map[string]string{}
	for name, path := range map[string]string{
		"bep.json":            p.bep(),
		"exec.log.zst":        filepath.Join(p.temp, "leg", "ordinary", "exec.log.zst"),
		"failed-targets.json": filepath.Join(p.temp, "leg-failed", "failed-targets.json"),
		"selection.json":      filepath.Join(p.temp, "ci-targets", "selection.json"),
	} {
		digest, err := reapiDigest(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		digests[name] = digest
	}
	if err := os.MkdirAll(p.r.spoolDir(), 0o700); err != nil {
		return nil, err
	}
	temp, err := os.CreateTemp(p.r.spoolDir(), ".archive-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(temp.Name())
	sum := sha256.New()
	counted := &countWriter{w: io.MultiWriter(temp, sum)}
	h := header{Run: p.req.Run, Repository: p.req.Repo, Staging: p.req.Staging, Push: p.req.Push, SHA: p.req.SHA, Arch: p.r.s.Arch, Written: p.r.now().UTC()}
	if err := p.writeArchive(counted, h); err != nil {
		_ = temp.Close()
		return nil, err
	}
	if err := temp.Close(); err != nil {
		return nil, err
	}
	h.Digest, h.Size = hex.EncodeToString(sum.Sum(nil)), counted.n
	sidecar, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(p.r.headerPath(h.Digest), sidecar, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(temp.Name(), p.r.archivePath(h.Digest)); err != nil {
		return nil, err
	}
	digests[ArchiveName] = h.Digest + "/" + strconv.FormatInt(h.Size, 10)
	return digests, nil
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n += int64(n)
	return n, err
}

func (p *pass) writeArchive(w io.Writer, h header) error {
	zw, err := zstd.NewWriter(w)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(zw)
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: "run.json", Mode: 0o644, Size: int64(len(data)), ModTime: h.Written}); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := addTree(tw, p.temp, "run"); err != nil {
		return err
	}
	for name, path := range p.testLogs() {
		if err := addFile(tw, path, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return errors.Join(tw.Close(), zw.Close())
}

// addTree adds each regular file under dir to the archive under prefix; a symbolic link is added
// as a link, never followed out of the tree.
func addTree(tw *tar.Writer, dir, prefix string) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || rel == "." {
			return err
		}
		name := filepath.ToSlash(filepath.Join(prefix, rel))
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777})
		case entry.Type().IsRegular():
			return addFile(tw, path, name)
		}
		return nil
	})
}

func addFile(tw *tar.Writer, path, name string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: info.Size(), ModTime: info.ModTime()}); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, info.Size())
	return err
}

// testLogs are the test.xml and test.log files the build events of the run's test commands name,
// by their name in the archive: testlogs/ and the path below Bazel's testlogs directory.
func (p *pass) testLogs() map[string]string {
	logs := map[string]string{}
	beps, _ := filepath.Glob(filepath.Join(p.temp, "*", "bep.json"))
	more, _ := filepath.Glob(filepath.Join(p.temp, "*", "*", "bep.json"))
	for _, bep := range append(beps, more...) {
		f, err := os.Open(bep)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 1<<20), 64<<20)
		for scanner.Scan() {
			var event struct {
				TestResult *struct {
					TestActionOutput []struct {
						Name string `json:"name"`
						URI  string `json:"uri"`
					} `json:"testActionOutput"`
				} `json:"testResult"`
			}
			if json.Unmarshal(scanner.Bytes(), &event) != nil || event.TestResult == nil {
				continue
			}
			for _, output := range event.TestResult.TestActionOutput {
				if output.Name != "test.xml" && output.Name != "test.log" {
					continue
				}
				u, err := url.Parse(output.URI)
				if err != nil || u.Scheme != "file" {
					continue
				}
				if _, below, ok := strings.Cut(u.Path, "/testlogs/"); ok {
					logs["testlogs/"+below] = u.Path
				}
			}
		}
		_ = f.Close()
	}
	return logs
}

// signature is the hex HMAC-SHA256 of one archive URL: its digest and its expiry.
func (r *Runner) signature(digest string, expires int64) string {
	mac := hmac.New(func() hash.Hash { return sha256.New() }, r.s.URLKey)
	_, _ = fmt.Fprintf(mac, "GET /a/%s\n%d", digest, expires)
	return hex.EncodeToString(mac.Sum(nil))
}

// SignedURL is a URL of the public archive listener for the archive of that digest, which expires
// urlLifetime from now.
func (r *Runner) SignedURL(digest string) (string, time.Time, error) {
	if !archiveDigest.MatchString(digest) {
		return "", time.Time{}, &APIError{Status: http.StatusNotFound, Code: CodeUnknownArchive, Message: "no archive has that digest"}
	}
	if _, err := os.Stat(r.archivePath(digest)); err != nil {
		return "", time.Time{}, &APIError{Status: http.StatusNotFound, Code: CodeUnknownArchive, Message: "the spool holds no archive " + digest}
	}
	expires := r.now().Add(urlLifetime).Truncate(time.Second)
	query := url.Values{"expires": {strconv.FormatInt(expires.Unix(), 10)}, "sig": {r.signature(digest, expires.Unix())}}
	return strings.TrimRight(r.s.PublicURL, "/") + "/a/" + digest + "?" + query.Encode(), expires, nil
}

// DropArchive removes an archive the bot acknowledged; nothing else removes one.
func (r *Runner) DropArchive(digest string) error {
	if !archiveDigest.MatchString(digest) {
		return &APIError{Status: http.StatusNotFound, Code: CodeUnknownArchive, Message: "no archive has that digest"}
	}
	err := os.Remove(r.archivePath(digest))
	if errors.Is(err, fs.ErrNotExist) {
		return &APIError{Status: http.StatusNotFound, Code: CodeUnknownArchive, Message: "the spool holds no archive " + digest}
	}
	if err != nil {
		return err
	}
	return os.Remove(r.headerPath(digest))
}

// Public is the public archive listener: GET /a/{digest} with a valid, unexpired signature over
// that digest and expiry, and nothing else. It reaches no route of the private API.
func (r *Runner) Public() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/a/{digest}", r.serveArchive)
	mux.HandleFunc("/", http.NotFound)
	return mux
}

func (r *Runner) serveArchive(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	digest := req.PathValue("digest")
	if !archiveDigest.MatchString(digest) {
		http.NotFound(w, req)
		return
	}
	query := req.URL.Query()
	expires, err := strconv.ParseInt(query.Get("expires"), 10, 64)
	sig, sigErr := hex.DecodeString(query.Get("sig"))
	now := r.now()
	switch {
	case err != nil || sigErr != nil || len(sig) == 0,
		now.Unix() > expires,
		expires > now.Add(urlLifetime+time.Minute).Unix(),
		!hmac.Equal(sig, mustHex(r.signature(digest, expires))):
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	f, err := os.Open(r.archivePath(digest))
	if err != nil {
		http.NotFound(w, req)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.Error(w, "the archive cannot be read", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/zstd")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	n, err := io.Copy(w, f)
	if err != nil || n != info.Size() {
		return
	}
	run, artifact := query.Get("run"), query.Get("artifact")
	if workflowRun.MatchString(run) && artifactName.MatchString(artifact) {
		r.archiveServed(digest, artifact, run)
	}
}

func mustHex(s string) []byte {
	b, _ := hex.DecodeString(s)
	return b
}
