// Command browser-inputs prepares verified, original Debian archives and the PGDG key for
// the browser image's named Docker build context. Downloads happen in prepare, before Docker;
// stage verifies Bazel's downloaded inputs and dereferences their runfiles symlinks.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/pins"
)

type archive struct {
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	Architecture string   `json:"architecture"`
	Filename     string   `json:"filename"`
	Size         int64    `json:"size"`
	SHA256       string   `json:"sha256"`
	URLs         []string `json:"urls"`
}

type packageLock struct {
	Architecture string    `json:"architecture"`
	Packages     []archive `json:"packages"`
}

type keyPin struct {
	URL    string
	SHA256 string
}

const usage = `usage: browser-inputs prepare --lock <path> --ci-tools <path> --out <dir>
       browser-inputs stage --lock <path> --ci-tools <path> --debs-dir <dir> --pgdg-key <path> --out <dir>`

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "prepare" && args[0] != "stage") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("browser-inputs "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	lockPath := flags.String("lock", "", "package lock JSON")
	toolsPath := flags.String("ci-tools", "", "tool manifest containing the pgdg-key pin")
	out := flags.String("out", "", "destination build context directory")
	var debsDir, pgdgKey string
	if args[0] == "stage" {
		flags.StringVar(&debsDir, "debs-dir", "", "directory containing the original Debian archives")
		flags.StringVar(&pgdgKey, "pgdg-key", "", "pinned PGDG key file")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *lockPath == "" || *toolsPath == "" || *out == "" ||
		(args[0] == "stage" && (debsDir == "" || pgdgKey == "")) {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	lock, key, err := readInputs(*lockPath, *toolsPath)
	if err == nil {
		err = stageInputs(args[0], lock, key, debsDir, pgdgKey, *out)
	}
	if err != nil {
		fmt.Fprintf(stderr, "browser-inputs: %v\n", err)
		return 1
	}
	return 0
}

func readInputs(lockPath, toolsPath string) (packageLock, keyPin, error) {
	var lock packageLock
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return lock, keyPin{}, err
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return lock, keyPin{}, fmt.Errorf("%s: %w", lockPath, err)
	}
	if lock.Architecture == "" || len(lock.Packages) == 0 {
		return lock, keyPin{}, fmt.Errorf("%s: missing architecture or packages", lockPath)
	}
	seen := make(map[string]bool, len(lock.Packages))
	for _, pkg := range lock.Packages {
		if pkg.Filename == "" || filepath.Base(pkg.Filename) != pkg.Filename ||
			strings.ContainsAny(pkg.Filename, "\\\r\n") || !strings.HasSuffix(pkg.Filename, ".deb") || seen[pkg.Filename] {
			return lock, keyPin{}, fmt.Errorf("%s: invalid or duplicate archive filename %q", lockPath, pkg.Filename)
		}
		seen[pkg.Filename] = true
		if pkg.Architecture != lock.Architecture && pkg.Architecture != "all" {
			return lock, keyPin{}, fmt.Errorf("%s: %s has architecture %s, not %s or all", lockPath, pkg.Filename, pkg.Architecture, lock.Architecture)
		}
		if pkg.Size <= 0 || !pins.ValidSHA256(pkg.SHA256) || len(pkg.URLs) == 0 {
			return lock, keyPin{}, fmt.Errorf("%s: %s needs a positive size, SHA-256 and URLs", lockPath, pkg.Filename)
		}
	}
	data, err = os.ReadFile(toolsPath)
	if err != nil {
		return lock, keyPin{}, err
	}
	row, ok := pins.RowNamed(pins.ParseRows(string(data)), "pgdg-key")
	if !ok {
		return lock, keyPin{}, fmt.Errorf("%s: no pgdg-key row", toolsPath)
	}
	key := keyPin{URL: row.Fields["url"], SHA256: row.Fields["digest"]}
	if key.URL == "" || !pins.ValidSHA256(key.SHA256) {
		return lock, key, fmt.Errorf("%s: pgdg-key needs a URL and SHA-256", toolsPath)
	}
	return lock, key, nil
}

func stageInputs(mode string, lock packageLock, key keyPin, debsDir, pgdgKey, out string) error {
	target := filepath.Join(out, "debs")
	if err := os.MkdirAll(target, 0755); err != nil {
		return err
	}
	filenames := make([]string, len(lock.Packages))
	expected := make(map[string]bool, len(lock.Packages))
	for index, pkg := range lock.Packages {
		// Apt decodes local file URIs. Keep URI escapes out of staged names, and
		// distinguish lock entries even when their archive digests are identical.
		filenames[index] = fmt.Sprintf("%d-%s.deb", index, pkg.SHA256)
		expected[filenames[index]] = true
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !expected[entry.Name()] || entry.IsDir() {
			return fmt.Errorf("%s contains stale input %q not in the package lock; use a clean output directory", target, entry.Name())
		}
	}
	// A failed refresh must not leave the previous manifest advertising complete inputs.
	if err := os.Remove(filepath.Join(out, "manifest.sha256")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if mode == "prepare" {
		if err := prepareInputs(lock, key, filenames, out); err != nil {
			return err
		}
	} else {
		buffer := make([]byte, 32*1024)
		for index, pkg := range lock.Packages {
			if err := stageFile(filepath.Join(debsDir, pkg.Filename), filepath.Join(target, filenames[index]), pkg.SHA256, pkg.Size, buffer); err != nil {
				return fmt.Errorf("%s: %w", pkg.Filename, err)
			}
		}
		if err := stageFile(pgdgKey, filepath.Join(out, "apt.postgresql.org.asc"), key.SHA256, -1, buffer); err != nil {
			return fmt.Errorf("pgdg-key: %w", err)
		}
	}
	// Downloads can finish in any order; the manifest always follows the lock.
	var manifest strings.Builder
	for index, pkg := range lock.Packages {
		fmt.Fprintf(&manifest, "%s  debs/%s\n", pkg.SHA256, filenames[index])
	}
	return os.WriteFile(filepath.Join(out, "manifest.sha256"), []byte(manifest.String()), 0644)
}

func prepareInputs(lock packageLock, key keyPin, filenames []string, out string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	client := &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
			MaxIdleConnsPerHost:   8,
		},
	}
	defer client.CloseIdleConnections()
	jobs := make(chan int)
	failures := make(chan error, 1)
	keyArchive := archive{Filename: "apt.postgresql.org.asc", URLs: []string{key.URL}, SHA256: key.SHA256, Size: -1}
	var workers sync.WaitGroup
	for range 4 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			buffer := make([]byte, 32*1024)
			for index := range jobs {
				pkg := keyArchive
				destination, name := "", "pgdg-key"
				if index < len(lock.Packages) {
					pkg = lock.Packages[index]
					destination, name = filepath.Join(out, "debs", filenames[index]), pkg.Filename
				} else {
					destination = filepath.Join(out, pkg.Filename)
				}
				if err := download(ctx, client, pkg.URLs, destination, pkg.SHA256, pkg.Size, buffer); err != nil {
					select {
					case failures <- fmt.Errorf("%s: %w", name, err):
						cancel()
					default:
					}
					return
				}
			}
		}()
	}
send:
	for index := 0; index <= len(lock.Packages); index++ {
		select {
		case jobs <- index:
		case <-ctx.Done():
			break send
		}
	}
	close(jobs)
	workers.Wait()
	select {
	case err := <-failures:
		return err
	default:
		return ctx.Err()
	}
}

// download retries transport errors, HTTP 429 and HTTP 5xx up to three times per URL,
// within a one-minute file deadline and the caller's overall deadline. Integrity failures
// and local write failures permit neither retries nor URL fallback.
func download(ctx context.Context, client *http.Client, urls []string, destination, digest string, size int64, buffer []byte) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var failures []error
	for _, url := range urls {
		for attempt := 0; attempt <= 3; attempt++ {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(failures, err)...)
			}
			if attempt > 0 {
				timer := time.NewTimer(500 * time.Millisecond << (attempt - 1))
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return errors.Join(append(failures, ctx.Err())...)
				}
			}
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return err
			}
			response, err := client.Do(request)
			retryable := true
			if err == nil {
				if response.StatusCode != http.StatusOK {
					err = fmt.Errorf("HTTP %s", response.Status)
					retryable = response.StatusCode == http.StatusTooManyRequests ||
						(response.StatusCode >= 500 && response.StatusCode <= 599)
				} else {
					retryable, err = copyVerified(response.Body, destination, digest, size, buffer)
					if err != nil && !retryable {
						response.Body.Close()
						return fmt.Errorf("%s: %w", url, err)
					}
				}
				response.Body.Close()
			}
			if err == nil {
				return nil
			}
			failures = append(failures, fmt.Errorf("%s: %w", url, err))
			if !retryable {
				break
			}
		}
	}
	return errors.Join(failures...)
}

func stageFile(source, destination, digest string, size int64, buffer []byte) error {
	real, err := filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	file, err := os.Open(real)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", source)
	}
	_, err = copyVerified(file, destination, digest, size, buffer)
	return err
}

// copyVerified writes a real file and exposes it at destination only after both checks pass.
// Its boolean distinguishes a source read failure (a transport error for a download) from a
// local write failure or rejected bytes, neither of which permits URL fallback.
func copyVerified(source io.Reader, destination, digest string, size int64, buffer []byte) (bool, error) {
	file, err := os.CreateTemp(filepath.Dir(destination), ".browser-input-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if size >= 0 {
		source = io.LimitReader(source, size+1)
	}
	hash := sha256.New()
	count, err := io.CopyBuffer(io.MultiWriter(file, hash), source, buffer)
	if err != nil {
		var local *os.PathError
		return !errors.As(err, &local), err
	}
	if size >= 0 && count != size {
		return false, fmt.Errorf("size mismatch: got %d bytes, want %d", count, size)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != digest {
		return false, fmt.Errorf("SHA-256 mismatch: got %s, want %s", got, digest)
	}
	if err := file.Chmod(0644); err != nil {
		return false, err
	}
	if err := file.Close(); err != nil {
		return false, err
	}
	return false, os.Rename(file.Name(), destination)
}
