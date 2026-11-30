// Package fetch acquires the exact tools CI's jobs use, checks every byte of each against a pin
// this repository already holds, and keeps the installed files in a user cache. Each pin is read
// from the file that holds it, so the package keeps no list of pins of its own, and the cache
// holds tools, never the result of a check.
//
// Each tool has a directory of its own under Cache.Dir, named by the tool and its version or
// digest. A directory is made whole in a temporary directory beside it and renamed into place, so
// one that exists is complete; callers that race each make their own, and the one renamed first
// is kept. Nothing in a directory changes after the rename.
package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// Cache is the directory the verified tool files live under, one subdirectory per tool and
// version or digest.
type Cache struct{ Dir string }

// DefaultCache is the legion-quality/tools directory of this user's cache directory.
func DefaultCache() (Cache, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return Cache{}, fmt.Errorf("find the user cache directory: %w", err)
	}
	return Cache{Dir: filepath.Join(dir, "legion-quality", "tools")}, nil
}

// Tool is one installed tool: its name, the version it reports, the directory to put first on
// PATH, and the environment it needs beside that.
type Tool struct {
	Name, Version, Bin string
	Env                []string
}

// hexSHA256 is a sha256 as the pins write one: 64 lowercase hex digits.
var hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// httpTransport carries every HTTP request of the package; a test points it at its own server.
var httpTransport http.RoundTripper = http.DefaultTransport

// httpsOnly refuses a request that is not HTTPS, a redirect's included, before base sends it.
type httpsOnly struct{ base http.RoundTripper }

// RoundTrip sends r through base where it is HTTPS.
func (h httpsOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		return nil, fmt.Errorf("%s is not an HTTPS address, and fetch reads no other", r.URL.Redacted())
	}
	return h.base.RoundTrip(r)
}

// transport is httpTransport held to HTTPS.
func transport() http.RoundTripper { return httpsOnly{httpTransport} }

// The most bytes a download of each tool reads before its digest is checked: many times each
// pinned release's size, so a release is never refused, and a server that sends without end is.
const (
	bunMaxBytes      = 256 << 20
	ghMaxBytes       = 128 << 20
	nodeMaxBytes     = 256 << 20
	yqMaxBytes       = 128 << 20
	manifestMaxBytes = 1 << 20
)

// download writes what url serves into a new temporary file in dir and returns the file's path
// and the hex sha256 of its bytes. An error names url and why; it leaves no file.
func download(ctx context.Context, url, dir string, limit int64) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", "", fmt.Errorf("fetch %s: %w", url, err)
	}
	resp, err := (&http.Client{Transport: transport()}).Do(req)
	if err != nil {
		return "", "", fmt.Errorf("fetch %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("fetch %s: the server answered %s", url, resp.Status)
	}
	f, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", "", fmt.Errorf("fetch %s: %w", url, err)
	}
	h := sha256.New()
	_, copyErr := copyAtMost(io.MultiWriter(f, h), resp.Body, limit)
	if err := errors.Join(copyErr, f.Close()); err != nil {
		removeFile(f.Name())
		return "", "", fmt.Errorf("fetch %s: %w", url, err)
	}
	return f.Name(), hex.EncodeToString(h.Sum(nil)), nil
}

// copyAtMost copies r to w, and refuses r once it holds more than limit bytes, having read at
// most one more.
func copyAtMost(w io.Writer, r io.Reader, limit int64) (int64, error) {
	n, err := io.Copy(w, io.LimitReader(r, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("it sends more than %d bytes: refused", limit)
	}
	return n, err
}

// checkDigest is nil where got, the sha256 of the file at path, is want. Otherwise it removes
// the file and returns an error naming what the bytes are and both digests.
func checkDigest(path, what, got, want string) error {
	if got == want {
		return nil
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("%s has sha256 %s, and the pin is %s: refused, and its bytes at %s could not be removed: %w", what, got, want, path, err)
	}
	return fmt.Errorf("%s has sha256 %s, and the pin is %s: refused, and its bytes removed", what, got, want)
}

// staleAfter is the age past which a temporary install directory is one a killed install left:
// no install runs for a day.
const staleAfter = 24 * time.Hour

// install returns the directory key (a slash path) names under c.Dir, filling it first with fill
// where it is not there yet. fill writes into a new temporary directory beside it, which is
// renamed into place whole; where another caller renamed its own first, that one is kept and
// this one's is removed. A fill that fails leaves nothing, and a temporary directory of the
// same key older than staleAfter, which a killed install left, is removed first.
func (c Cache) install(key string, fill func(dir string) error) (string, error) {
	if c.Dir == "" {
		return "", errors.New("the tool cache names no directory")
	}
	final := filepath.Join(c.Dir, filepath.FromSlash(key))
	if _, err := os.Lstat(final); err == nil {
		return final, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read the tool cache at %s: %w", final, err)
	}
	parent := filepath.Dir(final)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", fmt.Errorf("make the tool cache at %s: %w", parent, err)
	}
	prefix := ".tmp-" + filepath.Base(final) + "-"
	sweepStale(parent, prefix)
	tmp, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return "", fmt.Errorf("make the tool cache at %s: %w", parent, err)
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		removeAll(tmp)
		return "", fmt.Errorf("make the tool cache at %s: %w", tmp, err)
	}
	if err := fill(tmp); err != nil {
		removeAll(tmp)
		return "", err
	}
	if err := os.Rename(tmp, final); err != nil {
		removeAll(tmp)
		if _, statErr := os.Lstat(final); statErr == nil {
			return final, nil
		}
		return "", fmt.Errorf("put %s in the tool cache: %w", final, err)
	}
	return final, nil
}

// sweepStale removes each entry of dir named with prefix whose modification time is older than
// staleAfter; a failure is logged, since it changes no install.
func sweepStale(dir, prefix string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("fetch: read %s: %v", dir, err)
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		info, err := e.Info()
		if err == nil && time.Since(info.ModTime()) > staleAfter {
			removeAll(filepath.Join(dir, e.Name()))
		}
	}
}

// writeFileAtomic writes data to path through a temporary file beside it, so a reader finds the
// whole of data or nothing.
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-")
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		removeFile(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		removeFile(f.Name())
		return err
	}
	return nil
}

// removeAll removes dir, and logs a failure: the result it would change is already decided.
func removeAll(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		log.Printf("fetch: remove %s: %v", dir, err)
	}
}

// removeFile removes the file at path, and logs a failure: the result it would change is already
// decided.
func removeFile(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("fetch: remove %s: %v", path, err)
	}
}

// sha256Of is the hex sha256 of data.
func sha256Of(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// toolVersion runs args, a tool's version command, with env as its whole environment (nil is
// this process's), and returns its standard output trimmed.
func toolVersion(ctx context.Context, env []string, args ...string) (string, error) {
	r, err := proc.RunCommand(ctx, proc.Command{ID: "fetch-version", Args: args, Env: env, Timeout: time.Minute})
	if err != nil {
		return "", err
	}
	command := strings.Join(args, " ")
	if r.Incomplete != "" {
		return "", fmt.Errorf("%s: %s", command, r.Incomplete)
	}
	if r.ExitCode != 0 {
		return "", fmt.Errorf("%s exited %d: %s", command, r.ExitCode, strings.TrimSpace(r.Stderr))
	}
	return strings.TrimSpace(r.Stdout), nil
}
