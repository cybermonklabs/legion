package envoyload

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/klauspost/compress/zstd"
)

var dottedNumbers = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)*`)

// TestNoCapturedFileNamesABucketOrAHost verifies every committed captured fixture under
// testdata/captured/ still passes each rule by which the capture scrub refuses a file: it holds no
// credential and names no private bucket URL (gs://), internal or tailnet host (.internal, ts.net),
// Kubernetes label or annotation domain that is not public, or account, session or queue other than
// a placeholder, in the file, in its JSON escapes or in an encoded field. It names no private IPv4
// address (RFC 1918) written as dotted numbers, and every non-documentation fixture is accounted
// for in scrub-manifest.json with its exact size and SHA-256.
func TestNoCapturedFileNamesABucketOrAHost(t *testing.T) {
	t.Parallel()

	root := filepath.Join("testdata", "captured")
	manifestBytes, err := os.ReadFile(filepath.Join(root, "scrub-manifest.json"))
	if err != nil {
		t.Fatalf("read scrub-manifest.json: %v", err)
	}
	type manifestFile struct {
		Path   string `json:"path"`
		Mode   string `json:"mode"`
		Bytes  int    `json:"bytes"`
		SHA256 string `json:"sha256"`
	}
	var manifest struct {
		Schema int            `json:"schema"`
		Files  []manifestFile `json:"files"`
	}
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatalf("parse scrub-manifest.json: %v", err)
	}
	if manifest.Schema != 1 || len(manifest.Files) == 0 {
		t.Fatalf("scrub-manifest.json has schema=%d files=%d, want schema 1 with entries", manifest.Schema, len(manifest.Files))
	}
	listed := make(map[string]manifestFile, len(manifest.Files))
	for _, f := range manifest.Files {
		listed[f.Path] = f
	}

	scrub := newScrubber(nil)
	seen := make(map[string]bool)
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if rel != "README.md" && rel != "scrub-manifest.json" {
			seen[rel] = true
			if f, ok := listed[rel]; !ok {
				t.Errorf("%s is under testdata/captured/ but missing from scrub-manifest.json", rel)
			} else if sum := sha256Hex(data); len(data) != f.Bytes || sum != f.SHA256 {
				t.Errorf("%s holds %d bytes with SHA-256 %s, but scrub-manifest.json records %d bytes with SHA-256 %s",
					rel, len(data), sum, f.Bytes, f.SHA256)
			}
		}

		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			namesNothingPrivate(t, scrub, rel, data)
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	for path := range listed {
		if !seen[path] {
			t.Errorf("scrub-manifest.json lists %s which does not exist under %s", path, root)
		}
	}
}

func TestNoShortRunNamesABucketOrAHost(t *testing.T) {
	t.Parallel()
	scrub := newScrubber(nil)
	err := filepath.WalkDir(shortRunsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(path) != ".zst" {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		namesNothingPrivate(t, scrub, filepath.ToSlash(path), data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func namesNothingPrivate(t *testing.T, scrub *scrubber, rel string, data []byte) {
	t.Helper()
	switch filepath.Ext(rel) {
	case ".gz":
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("open %s: %v", rel, err)
		}
		data, err = io.ReadAll(gr)
		_ = gr.Close()
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
	case ".zst":
		zr, err := zstd.NewReader(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("open %s: %v", rel, err)
		}
		defer zr.Close()
		if data, err = io.ReadAll(zr); err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
	}
	for _, f := range scrub.residue(rel, data, "") {
		t.Errorf("%s:%d: %s", f.file, f.line, f.reason)
	}
	lower := bytes.ToLower(data)
	for _, loc := range dottedNumbers.FindAllIndex(lower, -1) {
		run := lower[loc[0]:loc[1]]
		if bytes.Count(run, []byte(".")) != 3 {
			continue
		}
		if addr, err := netip.ParseAddr(string(run)); err == nil && addr.IsPrivate() {
			line := 1 + bytes.Count(lower[:loc[0]], []byte("\n"))
			t.Errorf("%s:%d names the private address %s", rel, line, addr)
		}
	}
}

// TestNoCapturedSocketTableNamesAPrivateAddress reads node/proc-net-tcp, the driver container's
// /proc/net/tcp, with the harness's own reader (ParseProcNetTCP): the kernel writes each address
// in hex, which the dotted-number scan of TestNoCapturedFileNamesABucketOrAHost does not read. No
// socket names a private address (RFC 1918). The container's own address outside loopback is one
// address of a documentation range (RFC 5737), which names no host, and every socket that leaves
// the container names it: the table keeps those sockets, and that they share one address.
func TestNoCapturedSocketTableNamesAPrivateAddress(t *testing.T) {
	t.Parallel()
	sockets, err := ParseProcNetTCP(capturedBytes(t, "node/proc-net-tcp"))
	if err != nil {
		t.Fatal(err)
	}
	documentation := []netip.Prefix{
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
	}
	own := map[netip.Addr]int{}
	for i, s := range sockets {
		for _, a := range []netip.Addr{s.Local.Addr(), s.Remote.Addr()} {
			if a.IsPrivate() {
				t.Errorf("socket %d (%s to %s) names the private address %s", i, s.Local, s.Remote, a)
			}
		}
		local := s.Local.Addr()
		if local.IsLoopback() || local.IsUnspecified() {
			continue
		}
		own[local]++
		if !slices.ContainsFunc(documentation, func(p netip.Prefix) bool { return p.Contains(local) }) {
			t.Errorf("socket %d's own address %s is in none of the documentation ranges %v", i, local, documentation)
		}
	}
	if len(own) != 1 {
		t.Errorf("the sockets that leave the container have the own addresses %v, want one address shared by them all", own)
	}
}
