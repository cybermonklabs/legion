package envoyload

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestThePrometheusArchiveIsRefusedWhenItsDigestDiffers fetches a fake release archive through an
// injected fetch. Against the `promtool` row of this checkout's .github/ci-tools.yaml its SHA-256
// differs, and the fetch is refused, naming both digests, with nothing extracted; against a row
// whose digest is the archive's, the prometheus server alone is extracted, mode 0755.
func TestThePrometheusArchiveIsRefusedWhenItsDigestDiffers(t *testing.T) {
	t.Parallel()
	const version = "3.16.0"
	release := "prometheus-" + version + ".linux-amd64/"
	server := []byte("#!/bin/sh\necho the prometheus server\n")
	archive := fakeReleaseArchive(t, []archiveMember{
		{name: release},
		{name: release + "LICENSE", data: []byte("license")},
		{name: release + "promtool", data: []byte("#!/bin/sh\necho promtool\n")},
		{name: release + "prometheus", data: server},
	})
	archiveSHA256 := sha256Hex(archive)

	t.Run("this checkout's promtool row refuses the fake archive before extracting it", func(t *testing.T) {
		t.Parallel()
		checkout := harnessCheckout(t)
		pin, err := ReadPrometheusPin(checkout)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		var asked []string
		_, err = FetchPrometheus(t.Context(), checkout, filepath.Join(dir, "prometheus"), fakeArchiveFetch(&asked, archive))
		if err == nil || !strings.Contains(err.Error(), pin.Digest) || !strings.Contains(err.Error(), archiveSHA256) || !strings.Contains(err.Error(), "refused before extracting") {
			t.Fatalf("the fetch of an archive with SHA-256 %s against the row's digest %s answered %v; want a refusal naming both", archiveSHA256, pin.Digest, err)
		}
		if !slices.Equal(asked, []string{pin.URL}) {
			t.Errorf("the fetch asked for %v; want the row's primary %s alone", asked, pin.URL)
		}
		requireDirHolds(t, dir)
	})

	t.Run("a row whose digest is the archive's extracts the server alone", func(t *testing.T) {
		t.Parallel()
		checkout := testCIToolsCheckout(t, version, archiveSHA256)
		dir := t.TempDir()
		binary := filepath.Join(dir, "bin", "prometheus")
		var asked []string
		got, err := FetchPrometheus(t.Context(), checkout, binary, fakeArchiveFetch(&asked, archive))
		if err != nil {
			t.Fatal(err)
		}
		wantURL := "https://releases.example/v" + version + "/prometheus-" + version + ".linux-amd64.tar.gz"
		if !slices.Equal(asked, []string{wantURL}) {
			t.Errorf("the fetch asked for %v; want the row's primary %s alone", asked, wantURL)
		}
		data, err := os.ReadFile(binary)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(data, server) {
			t.Errorf("the extracted binary holds %q; want the archive's prometheus %q", data, server)
		}
		info, err := os.Stat(binary)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o755 {
			t.Errorf("the extracted binary has mode %o; want 755", perm)
		}
		requireDirHolds(t, filepath.Dir(binary), "prometheus")
		if got.Binary != binary || got.ArchiveSHA256 != archiveSHA256 || got.Pin != (PrometheusPin{Version: version, Digest: archiveSHA256, URL: wantURL}) {
			t.Errorf("the fetch answered %+v", got)
		}
		if id := got.Identity(); *id != (HarnessPrometheus{Version: version, ArchiveSHA256: archiveSHA256}) {
			t.Errorf("the build identity records %+v; want version %s and archive SHA-256 %s", *id, version, archiveSHA256)
		}
	})

	t.Run("an archive of the row's digest without the server is refused", func(t *testing.T) {
		t.Parallel()
		noServer := fakeReleaseArchive(t, []archiveMember{{name: release + "promtool", data: []byte("promtool")}})
		checkout := testCIToolsCheckout(t, version, sha256Hex(noServer))
		dir := t.TempDir()
		var asked []string
		_, err := FetchPrometheus(t.Context(), checkout, filepath.Join(dir, "prometheus"), fakeArchiveFetch(&asked, noServer))
		if err == nil || !strings.Contains(err.Error(), release+"prometheus") {
			t.Fatalf("the fetch of an archive with no server answered %v; want a refusal naming %sprometheus", err, release)
		}
		requireDirHolds(t, dir)
	})

	t.Run("a manifest without one promtool row is refused", func(t *testing.T) {
		t.Parallel()
		for _, rows := range []string{"", promtoolRowYAML(version, archiveSHA256) + promtoolRowYAML(version, archiveSHA256)} {
			checkout := t.TempDir()
			writeCITools(t, checkout, "tools:\n"+craneRowYAML+rows)
			if _, err := ReadPrometheusPin(checkout); err == nil || !strings.Contains(err.Error(), `rows named "promtool"`) {
				t.Errorf("a manifest with the rows\n%s\nreads %v; want a refusal of its promtool rows", rows, err)
			}
		}
	})
}

// archiveMember is one member of a fake release archive: a directory where data is nil and the
// name ends in "/".
type archiveMember struct {
	name string
	data []byte
}

// fakeReleaseArchive is a gzipped tarball of members, in their order.
func fakeReleaseArchive(t *testing.T, members []archiveMember) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, m := range members {
		h := &tar.Header{Name: m.name, Mode: 0o755, Size: int64(len(m.data)), Typeflag: tar.TypeReg}
		if strings.HasSuffix(m.name, "/") {
			h.Typeflag, h.Size = tar.TypeDir, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// fakeArchiveFetch answers archive for any URL and appends each URL asked for to asked.
func fakeArchiveFetch(asked *[]string, archive []byte) ArchiveFetch {
	return func(_ context.Context, url string) (io.ReadCloser, error) {
		*asked = append(*asked, url)
		return io.NopCloser(bytes.NewReader(archive)), nil
	}
}

// craneRowYAML is a row of another tool, which a read of the promtool row passes over.
const craneRowYAML = `  - name: crane
    version: 0.22.1
    digest: 0000000000000000000000000000000000000000000000000000000000000000
    primary: https://releases.example/crane.tar.gz
`

// promtoolRowYAML is a promtool row of version and digest, with its primary on a host of its own.
func promtoolRowYAML(version, digest string) string {
	return "  - name: promtool\n    version: " + version + "\n    digest: " + digest +
		"\n    digest_of: the release tarball, whole\n    primary: https://releases.example/v" + version + "/prometheus-" + version + ".linux-amd64.tar.gz\n"
}

// testCIToolsCheckout is a checkout whose .github/ci-tools.yaml has a promtool row of version
// and digest beside another tool's row.
func testCIToolsCheckout(t *testing.T, version, digest string) string {
	t.Helper()
	checkout := t.TempDir()
	writeCITools(t, checkout, "tools:\n"+craneRowYAML+promtoolRowYAML(version, digest))
	return checkout
}

// writeCITools writes manifest as checkout's .github/ci-tools.yaml.
func writeCITools(t *testing.T, checkout, manifest string) {
	t.Helper()
	path := filepath.Join(checkout, filepath.FromSlash(ciToolsPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

// requireDirHolds fails unless dir holds exactly the files names.
func requireDirHolds(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, names) {
		t.Errorf("%s holds %v; want %v", dir, got, names)
	}
}
