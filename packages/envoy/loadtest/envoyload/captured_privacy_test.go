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
	"strings"
	"testing"
)

// dottedNumbers finds each run of digits joined by single dots, such as 192.0.2.19 or 2.15.3;
// a run of four that netip reads is an IPv4 address.
var dottedNumbers = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)*`)

// TestNoCapturedFileNamesABucketOrAHost verifies every committed captured fixture under
// testdata/captured/ is free of private bucket URLs (gs://), private internal or tailnet host
// names (.internal, ts.net), private IPv4 addresses (RFC 1918) written as dotted numbers, and
// non-public Kubernetes label or annotation domains, and that every non-documentation fixture is
// accounted for in scrub-manifest.json with its exact size and SHA-256.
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

	forbidden := []struct {
		name string
		re   *regexp.Regexp
	}{
		{"a gs:// bucket URL", regexp.MustCompile(`(?i)gs://`)},
		{"a .internal host", regexp.MustCompile(`(?i)[a-z0-9-]+\.internal\b`)},
		{"a ts.net host", regexp.MustCompile(`(?i)[a-z0-9-]+\.ts\.net\b`)},
	}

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

		if strings.HasSuffix(rel, ".gz") {
			gr, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				return err
			}
			data, err = io.ReadAll(gr)
			_ = gr.Close()
			if err != nil {
				return err
			}
		}
		lower := bytes.ToLower(data)
		for _, rule := range forbidden {
			if loc := rule.re.FindIndex(lower); loc != nil {
				line := 1 + bytes.Count(lower[:loc[0]], []byte("\n"))
				t.Errorf("%s:%d names %s", rel, line, rule.name)
			}
		}
		for _, re := range labelKeyRules {
			for _, m := range re.FindAllSubmatchIndex(lower, -1) {
				domain := string(lower[m[2]:m[3]])
				if !publicLabelDomain(domain) {
					line := 1 + bytes.Count(lower[:m[2]], []byte("\n"))
					t.Errorf("%s:%d names a label or annotation key under non-public domain %q", rel, line, domain)
				}
			}
		}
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
