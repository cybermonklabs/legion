package envoyload

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/programfile"
)

// The evaluator's Prometheus is the release the `promtool` row of .github/ci-tools.yaml pins
// (README "An unsandboxed class"): that row's version, its digest of the whole release tarball and
// its primary URL. The harness holds no pin of its own; it reads the row at its own checkout.
const (
	// ciToolsPath is the tool manifest, relative to a checkout of the repository.
	ciToolsPath = ".github/ci-tools.yaml"
	// prometheusRow is the row whose tarball holds the prometheus server beside promtool.
	prometheusRow = "promtool"
)

// PrometheusPin is the `promtool` row of .github/ci-tools.yaml: the release's version, the
// SHA-256 of its whole linux-amd64 tarball, and the URL the tarball is fetched from.
type PrometheusPin struct {
	Version string
	Digest  string
	URL     string
}

// member is the path of the prometheus server inside the release tarball.
func (p PrometheusPin) member() string {
	return "prometheus-" + p.Version + ".linux-amd64/prometheus"
}

// ReadPrometheusPin reads the `promtool` row of .github/ci-tools.yaml in checkout. It refuses a
// manifest with no such row or with two, a row with no version, a digest that is not a SHA-256,
// and a primary URL that is not the release's linux-amd64 tarball of that version.
func ReadPrometheusPin(checkout string) (PrometheusPin, error) {
	file := filepath.Join(checkout, filepath.FromSlash(ciToolsPath))
	data, err := os.ReadFile(file)
	if err != nil {
		return PrometheusPin{}, fmt.Errorf("prometheus pin: %w", err)
	}
	// The manifest's rows carry more keys than these; a read of the pin needs these alone.
	var manifest struct {
		Tools []struct {
			Name    string `yaml:"name"`
			Version string `yaml:"version"`
			Digest  string `yaml:"digest"`
			Primary string `yaml:"primary"`
		} `yaml:"tools"`
	}
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return PrometheusPin{}, fmt.Errorf("prometheus pin: %s: %w", file, err)
	}
	var pins []PrometheusPin
	for _, row := range manifest.Tools {
		if row.Name == prometheusRow {
			pins = append(pins, PrometheusPin{Version: row.Version, Digest: row.Digest, URL: row.Primary})
		}
	}
	if len(pins) != 1 {
		return PrometheusPin{}, fmt.Errorf("prometheus pin: %s has %d rows named %q; want one", file, len(pins), prometheusRow)
	}
	pin := pins[0]
	var problems []error
	if pin.Version == "" {
		problems = append(problems, errors.New("no version"))
	}
	if !sha256Pattern.MatchString(pin.Digest) {
		problems = append(problems, fmt.Errorf("the digest %q is not a SHA-256 of 64 lowercase hex digits", pin.Digest))
	}
	if want := "/prometheus-" + pin.Version + ".linux-amd64.tar.gz"; !strings.HasPrefix(pin.URL, "https://") || !strings.HasSuffix(pin.URL, want) {
		problems = append(problems, fmt.Errorf("the primary %q is no https URL of a file ending %s", pin.URL, want))
	}
	if len(problems) > 0 {
		return PrometheusPin{}, fmt.Errorf("prometheus pin: the %q row of %s: %w", prometheusRow, file, errors.Join(problems...))
	}
	return pin, nil
}

// ArchiveFetch answers the bytes at url. FetchPrometheus closes the reader.
type ArchiveFetch func(ctx context.Context, url string) (io.ReadCloser, error)

// HTTPArchiveFetch fetches with client, refusing any answer but 200.
func HTTPArchiveFetch(client *http.Client) ArchiveFetch {
	return func(ctx context.Context, url string) (io.ReadCloser, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("GET %s answered %s", url, resp.Status)
		}
		return resp.Body, nil
	}
}

// FetchedPrometheus is a Prometheus server FetchPrometheus extracted: the binary's path, the pin
// it was checked against and the SHA-256 of the archive it came from.
type FetchedPrometheus struct {
	Binary        string
	Pin           PrometheusPin
	ArchiveSHA256 string
}

// Identity is the harness's record of the release (HarnessMeta.Prometheus). FetchPrometheus
// refuses every archive whose SHA-256 is not the pin's digest, so the ArchiveSHA256 recorded is
// the digest of the `promtool` row too.
func (f FetchedPrometheus) Identity() *HarnessPrometheus {
	return &HarnessPrometheus{Version: f.Pin.Version, ArchiveSHA256: f.ArchiveSHA256}
}

// FetchPrometheus reads the `promtool` row of checkout's .github/ci-tools.yaml, fetches the
// release tarball at its primary URL (with an HTTP client of its own where fetch is nil), and
// extracts the prometheus server alone to binary, mode 0755. The archive is spooled beside binary
// and hashed as it arrives; one whose SHA-256 is not the row's digest is refused, naming both,
// before a byte of it is unpacked, and nothing is left at binary.
func FetchPrometheus(ctx context.Context, checkout, binary string, fetch ArchiveFetch) (FetchedPrometheus, error) {
	pin, err := ReadPrometheusPin(checkout)
	if err != nil {
		return FetchedPrometheus{}, err
	}
	if fetch == nil {
		fetch = HTTPArchiveFetch(&http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()})
	}
	dir := filepath.Dir(binary)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return FetchedPrometheus{}, fmt.Errorf("prometheus fetch: %w", err)
	}
	archive, err := os.CreateTemp(dir, ".prometheus-archive-*")
	if err != nil {
		return FetchedPrometheus{}, fmt.Errorf("prometheus fetch: %w", err)
	}
	defer func() {
		_ = archive.Close()
		_ = os.Remove(archive.Name())
	}()
	sum, err := spoolArchive(ctx, fetch, pin.URL, archive)
	if err != nil {
		return FetchedPrometheus{}, err
	}
	if sum != pin.Digest {
		return FetchedPrometheus{}, fmt.Errorf("prometheus fetch: the archive from %s has SHA-256 %s, not the digest %s of the %q row of %s: refused before extracting anything", pin.URL, sum, pin.Digest, prometheusRow, ciToolsPath)
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return FetchedPrometheus{}, fmt.Errorf("prometheus fetch: %w", err)
	}
	if err := extractMember(archive, pin.member(), binary); err != nil {
		return FetchedPrometheus{}, fmt.Errorf("prometheus fetch: %s: %w", pin.URL, err)
	}
	return FetchedPrometheus{Binary: binary, Pin: pin, ArchiveSHA256: sum}, nil
}

// spoolArchive writes the bytes fetch answers for url to archive and answers their SHA-256.
func spoolArchive(ctx context.Context, fetch ArchiveFetch, url string, archive *os.File) (string, error) {
	body, err := fetch(ctx, url)
	if err != nil {
		return "", fmt.Errorf("prometheus fetch: %w", err)
	}
	defer func() { _ = body.Close() }()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(archive, h), body); err != nil {
		return "", fmt.Errorf("prometheus fetch: reading %s: %w", url, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// extractMember writes the regular file member of the gzipped tarball r to dest, mode 0755,
// through a file beside dest that it renames into place, so dest holds the whole member or
// nothing.
func extractMember(r io.Reader, member, dest string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("the archive holds no %s", member)
		}
		if err != nil {
			return err
		}
		if path.Clean(strings.TrimPrefix(h.Name, "./")) != member {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("the archive's %s is no regular file", member)
		}
		return writeExecutable(tr, dest)
	}
}

// writeExecutable writes r, a reader of the spooled local archive, to dest, mode 0755: under the
// fork lock (programfile.Write) into a new file of a random name beside dest, then renamed into
// place.
func writeExecutable(r io.Reader, dest string) error {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(dest), ".prometheus-binary-"+hex.EncodeToString(suffix[:]))
	if err := programfile.Write(tmp, os.O_EXCL, 0o755, r); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			_ = os.Remove(tmp)
		}
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
