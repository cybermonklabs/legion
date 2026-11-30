package fetch

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bunRows is a .github/ci-tools.yaml holding the three bun rows of version at digest, and a
// row of another tool.
func bunRows(version, digest string) []byte {
	var b strings.Builder
	b.WriteString("registry: ghcr.io/example/ci\ntools:\n  - name: crane\n    version: 0.22.1\n    digest: " + strings.Repeat("0", 64) + "\n")
	for _, row := range []string{"bun-linux-x64", "bun-linux-x64-baseline", "bun-linux-aarch64"} {
		b.WriteString("  - name: " + row + "\n    version: " + version + "\n    digest: " + digest +
			"\n    second_source: npm\n    npm_package: \"@oven/" + row + "\"\n    npm_member: package/bin/bun\n")
	}
	return []byte(b.String())
}

// sha256Hex is the hex sha256 of b.
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// zipOf is a zip archive holding member with body.
func zipOf(t *testing.T, member string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, err := w.Create(member)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tgzOf is a gzipped tar holding member with body, executable.
func tgzOf(t *testing.T, member string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)
	if err := w.WriteHeader(&tar.Header{Name: member, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// serveBun serves, for any bun row, the GitHub zip of body unless zipMissing, and the npm
// tarball of body, at the addresses Bun's two sources have; it points both bases at the server.
func serveBun(t *testing.T, version string, body []byte, zipMissing bool) {
	t.Helper()
	srv := serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if row, ok := strings.CutSuffix(strings.TrimPrefix(p, "/release/bun-v"+version+"/"), ".zip"); ok && !zipMissing {
			_, _ = w.Write(zipOf(t, row+"/bun", body))
			return
		}
		if rest, ok := strings.CutPrefix(p, "/npm/@oven/"); ok {
			row, _, _ := strings.Cut(rest, "/")
			if p == "/npm/@oven/"+row+"/-/"+row+"-"+version+".tgz" {
				_, _ = w.Write(tgzOf(t, "package/bin/bun", body))
				return
			}
		}
		http.NotFound(w, r)
	}))
	setVar(t, &bunReleaseBase, srv.URL+"/release/")
	setVar(t, &bunNpmBase, srv.URL+"/npm")
}

// bunMismatch is the Bun half of TestExactGoAndBunMismatch.
func bunMismatch(t *testing.T) {
	t.Run("the row is the one setup-bun's step 3 chooses", func(t *testing.T) {
		withAVX2 := []byte("flags\t\t: fpu vme sse4_2 avx avx2 bmi2\n")
		withoutAVX2 := []byte("flags\t\t: fpu vme sse4_2 avx\n")
		cases := []struct {
			name, machine string
			cpuinfo       []byte
			readErr       error
			want          string
		}{
			{"x86_64 with avx2", "x86_64", withAVX2, nil, "bun-linux-x64"},
			{"x86_64 without avx2", "x86_64", withoutAVX2, nil, "bun-linux-x64-baseline"},
			{"x86_64 with an unreadable /proc/cpuinfo", "x86_64", nil, errors.New("permission denied"), "bun-linux-x64-baseline"},
			{"aarch64", "aarch64", nil, nil, "bun-linux-aarch64"},
			{"arm64", "arm64", nil, nil, "bun-linux-aarch64"},
		}
		for _, tc := range cases {
			got, err := bunRowName(tc.machine, tc.cpuinfo, tc.readErr)
			if err != nil || got != tc.want {
				t.Errorf("%s: bunRowName = %q, %v; want %q", tc.name, got, err, tc.want)
			}
		}
		if got, err := bunRowName("riscv64", nil, nil); err == nil {
			t.Errorf("riscv64: bunRowName = %q, want a refusal", got)
		}
	})

	t.Run("a .bun-version the row does not hold is refused before any download", func(t *testing.T) {
		useTransport(t, noNetwork{t})
		_, err := Cache{Dir: t.TempDir()}.Bun(context.Background(), "1.4.3", bunRows("1.4.4", strings.Repeat("a", 64)))
		if err == nil || !strings.Contains(err.Error(), "1.4.3") || !strings.Contains(err.Error(), "1.4.4") {
			t.Fatalf("Bun = %v, want a refusal naming 1.4.3 and the row's 1.4.4", err)
		}
	})

	t.Run("a ci-tools.yaml without this machine's row is refused", func(t *testing.T) {
		useTransport(t, noNetwork{t})
		rows := []byte("tools:\n  - name: crane\n    version: 0.22.1\n    digest: " + strings.Repeat("0", 64) + "\n")
		if _, err := (Cache{Dir: t.TempDir()}).Bun(context.Background(), "1.4.4", rows); err == nil {
			t.Fatal("Bun accepted a manifest with no bun row")
		}
	})

	stub := buildStub(t, t.TempDir(), "bun", replyStub, map[string]string{"reply": "1.4.4"})
	stubBytes, err := os.ReadFile(stub)
	if err != nil {
		t.Fatal(err)
	}
	pinned := sha256Hex(stubBytes)

	t.Run("a binary whose sha256 is not the row's is refused and removed", func(t *testing.T) {
		bad := []byte("#!/bin/sh\necho 1.4.4\n")
		serveBun(t, "1.4.4", bad, false)
		cache := Cache{Dir: t.TempDir()}
		_, err := cache.Bun(context.Background(), "1.4.4", bunRows("1.4.4", pinned))
		if err == nil || !strings.Contains(err.Error(), pinned) || !strings.Contains(err.Error(), sha256Hex(bad)) {
			t.Fatalf("Bun = %v, want a refusal naming the row's %s and the served %s", err, pinned, sha256Hex(bad))
		}
		if files := regularFiles(t, cache.Dir); len(files) != 0 {
			t.Fatalf("the refused bytes are still in the cache: %q", files)
		}
	})

	for _, zipMissing := range []bool{false, true} {
		name := "the pinned binary from the release zip installs bun and bunx"
		if zipMissing {
			name = "the pinned binary from npm, when the release zip is missing, installs bun and bunx"
		}
		t.Run(name, func(t *testing.T) {
			serveBun(t, "1.4.4", stubBytes, zipMissing)
			cache := Cache{Dir: t.TempDir()}
			tool, err := cache.Bun(context.Background(), "1.4.4", bunRows("1.4.4", pinned))
			if err != nil {
				t.Fatalf("Bun: %v", err)
			}
			if tool.Name != "bun" || tool.Version != "1.4.4" {
				t.Fatalf("Bun = %+v, want bun 1.4.4", tool)
			}
			got, err := os.ReadFile(filepath.Join(tool.Bin, "bun"))
			if err != nil || sha256Hex(got) != pinned {
				t.Fatalf("the installed bun's sha256 is %s (%v), want %s", sha256Hex(got), err, pinned)
			}
			if link, err := os.Readlink(filepath.Join(tool.Bin, "bunx")); err != nil || link != "bun" {
				t.Fatalf("bunx links to %q (%v), want bun", link, err)
			}
			useTransport(t, noNetwork{t})
			if again, err := cache.Bun(context.Background(), "1.4.4", bunRows("1.4.4", pinned)); err != nil || again.Bin != tool.Bin || again.Version != tool.Version {
				t.Fatalf("the cached Bun = %+v, %v; want %+v", again, err, tool)
			}
		})
	}
}
