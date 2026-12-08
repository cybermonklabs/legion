package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// originalInputFixture keeps the resolution request independent of later production recipe edits.
// Its key is fixture metadata, not another pin of the live PostgreSQL key.
func originalInputFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	key := sha256.Sum256([]byte("fixture signing key"))
	recipe := fmt.Sprintf(`FROM %s
ARG PG_MAJOR=18
ARG PGDG_KEY_SHA256=%x
RUN set -eux; \
    apt-get install -y --no-install-recommends \
      "postgresql-${PG_MAJOR}" \
      "postgresql-client-${PG_MAJOR}" \
      "postgresql-${PG_MAJOR}-pgvector" \
      python3 \
      python3-yaml \
      util-linux \
      jq \
      fontconfig \
      fonts-dejavu-core \
      unzip \
      build-essential \
      gstreamer1.0-tools; \
    apt-get clean
`, playwrightImage, key)
	for path, text := range map[string]string{
		browserDockerfile:        recipe,
		".github/ci-tools.yaml":  fmt.Sprintf("pins:\n  - name: pgdg-key\n    version: fixture\n    url: https://www.postgresql.org/media/keys/ACCC4CF8.asc\n    digest: %x\n", key),
		".github/ci-images.yaml": "images: []\n",
	} {
		destination := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(destination, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return root, recipe
}

func TestOriginalBrowserInputsRefuseDrift(t *testing.T) {
	for _, change := range []struct{ name, before, after, want string }{
		{"self-built base", playwrightImage, "different-base", "is not the independent pinned Playwright image"},
		{"changed request", "      build-essential", "      make", "Dockerfile request is not the original twelve packages"},
		{"recommends enabled", "apt-get install -y --no-install-recommends", "apt-get install -y", "Dockerfile request is not the original twelve packages"},
		{"different key", "ARG PGDG_KEY_SHA256=", "ARG PGDG_KEY_SHA256=0", "pgdg-key row and Dockerfile must declare the same pinned PostgreSQL key"},
	} {
		t.Run(change.name, func(t *testing.T) {
			root, recipe := originalInputFixture(t)
			if _, err := readInputs(root); err != nil {
				t.Fatalf("unchanged fixture refused: %v", err)
			}
			path := filepath.Join(root, browserDockerfile)
			changed := strings.Replace(recipe, change.before, change.after, 1)
			if changed == recipe {
				t.Fatalf("fixture did not change %q", change.before)
			}
			if err := os.WriteFile(path, []byte(changed), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := readInputs(root); err == nil || !strings.Contains(err.Error(), change.want) {
				t.Fatalf("want refusal containing %q; got %v", change.want, err)
			}
		})
	}
}

type archiveFixture struct {
	dir, uris, simulation, base, controls, records, targets string
}

func newArchiveFixture(t *testing.T) archiveFixture {
	t.Helper()
	f := archiveFixture{dir: t.TempDir(), base: "libdemo\t1\tamd64\tinstalled\nalready\t5\tall\tinstalled\nobsolete\t3\tamd64\tinstalled\n", simulation: "Inst compiler (2 example:noble [amd64])\nInst libdemo [1] (2 example:noble [amd64])\nRemv obsolete [3]\n", targets: "URI: https://archive.example/ubuntu/dists/noble/main/binary-amd64/Packages\nFilename: /var/lib/apt/lists/example_Packages.lz4\nIdentifier: Packages\nArchitecture: amd64\nTrusted: yes\n\n"}
	for _, name := range []string{"compiler", "libdemo"} {
		data := []byte("tiny fixture archive for " + name + "\n")
		filename := name + "_2_amd64.deb"
		if err := os.WriteFile(filepath.Join(f.dir, filename), data, 0644); err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(data)
		digest := hex.EncodeToString(hash[:])
		f.uris += fmt.Sprintf("'https://archive.example/ubuntu/pool/%s' %s %d SHA256:%s\n", filename, filename, len(data), digest)
		f.controls += filename + "\t" + name + "\t2\tamd64\n"
		f.records += fmt.Sprintf("Package: %s\nVersion: 2\nArchitecture: amd64\nFilename: pool/%s\nSize: %d\nSHA256: %s\nDescription: fixture\n continuation\n\n", name, filename, len(data), digest)
	}
	return f
}

func (f archiveFixture) lock() ([]lockedPackage, []installedPackage, error) {
	uris, err := parseURIs(f.uris)
	if err != nil {
		return nil, nil, err
	}
	base, err := basePackages(f.base)
	if err != nil {
		return nil, nil, err
	}
	targets, err := deb822(f.targets)
	if err != nil {
		return nil, nil, err
	}
	return lockPackages(f.dir, f.simulation, f.controls, f.records, uris, base, targets)
}

func TestArchiveLockComplete(t *testing.T) {
	f := newArchiveFixture(t)
	packages, removals, err := f.lock()
	if err != nil {
		t.Fatal(err)
	}
	if len(packages) != 2 || packages[0].Name != "compiler" || packages[0].Action != "install" || packages[1].Action != "upgrade" || packages[1].PreviousVersion != "1" || len(removals) != 1 || removals[0].Name != "obsolete" {
		t.Fatalf("wrong complete transaction: %+v; removed %+v", packages, removals)
	}
	base, err := basePackages(f.base)
	if err != nil {
		t.Fatal(err)
	}
	request, err := resolvedRequests([]string{"compiler", "already"}, base, packages, removals)
	if err != nil {
		t.Fatal(err)
	}
	if len(request) != 2 || request[0].AlreadyInstalled || request[0].Version != "2" || !request[1].AlreadyInstalled || request[1].Version != "5" {
		t.Fatalf("wrong direct request: %+v", request)
	}
	if _, err := resolvedRequests([]string{"obsolete"}, base, packages, removals); err == nil {
		t.Fatal("removed direct request accepted")
	}
}

func TestArchiveLockRejectsIncompleteOrCorruptInputs(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*testing.T, *archiveFixture)
	}{
		{"malformed URI", "malformed archive URI", func(t *testing.T, f *archiveFixture) { f.uris = strings.ReplaceAll(f.uris, "SHA256:", "SHA256:bad:") }},
		{"missing URI", "missing archive entries", func(t *testing.T, f *archiveFixture) { f.uris = strings.SplitN(f.uris, "\n", 2)[1] }},
		{"missing archive", "missing archive", func(t *testing.T, f *archiveFixture) {
			if err := os.Remove(filepath.Join(f.dir, "compiler_2_amd64.deb")); err != nil {
				t.Fatal(err)
			}
		}},
		{"digest mismatch", "digest mismatch", func(t *testing.T, f *archiveFixture) {
			path := filepath.Join(f.dir, "compiler_2_amd64.deb")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data[0] ^= 1
			if err := os.WriteFile(path, data, 0644); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing control", "missing archive entries", func(t *testing.T, f *archiveFixture) { f.controls = strings.SplitN(f.controls, "\n", 2)[1] }},
		{"malformed control", "malformed archive control", func(t *testing.T, f *archiveFixture) { f.controls = "compiler\t2\n" }},
		{"wrong architecture", "malformed archive control", func(t *testing.T, f *archiveFixture) {
			f.controls = strings.ReplaceAll(f.controls, "\tamd64", "\tarm64")
		}},
		{"duplicate control", "duplicate archive control", func(t *testing.T, f *archiveFixture) { f.controls += f.controls }},
		{"wrong version", "inconsistent transaction/control", func(t *testing.T, f *archiveFixture) { f.controls = strings.ReplaceAll(f.controls, "\t2\t", "\t3\t") }},
		{"missing selected package", "missing archive entries", func(t *testing.T, f *archiveFixture) { f.simulation += "Inst extra (1 example:noble [amd64])\n" }},
		{"bad simulation", "malformed simulated install", func(t *testing.T, f *archiveFixture) { f.simulation += "Inst broken\n" }},
		{"unsigned index", "no trusted amd64", func(t *testing.T, f *archiveFixture) {
			f.targets = strings.ReplaceAll(f.targets, "Trusted: yes", "Trusted: no")
		}},
		{"missing index", "no trusted amd64", func(t *testing.T, f *archiveFixture) { f.targets = "" }},
		{"index digest mismatch", "no signed-index SHA256", func(t *testing.T, f *archiveFixture) {
			f.records = strings.ReplaceAll(f.records, "SHA256:", "Missing-SHA256:")
		}},
		{"index filename mismatch", "no signed-index SHA256", func(t *testing.T, f *archiveFixture) {
			f.records = strings.ReplaceAll(f.records, "Filename: pool/", "Filename: elsewhere/")
		}},
		{"missing signed record", "no signed-index SHA256", func(t *testing.T, f *archiveFixture) { f.records = "" }},
		{"malformed signed record", "malformed deb822", func(t *testing.T, f *archiveFixture) { f.records = "Package compiler\n" }},
		{"duplicate signed field", "duplicate deb822", func(t *testing.T, f *archiveFixture) {
			f.records = strings.ReplaceAll(f.records, "Version: 2", "Version: 2\nVersion: 2")
		}},
		{"extra archive", "unlisted archive entry", func(t *testing.T, f *archiveFixture) {
			if err := os.WriteFile(filepath.Join(f.dir, "extra.deb"), []byte("extra"), 0644); err != nil {
				t.Fatal(err)
			}
		}},
		{"incomplete download", "incomplete archive downloads", func(t *testing.T, f *archiveFixture) {
			if err := os.Mkdir(filepath.Join(f.dir, "partial"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.dir, "partial/unlisted.deb"), []byte("partial"), 0644); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink archive", "not a regular file", func(t *testing.T, f *archiveFixture) {
			path := filepath.Join(f.dir, "compiler_2_amd64.deb")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("libdemo_2_amd64.deb", path); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory traversal", "invalid or duplicate archive filename", func(t *testing.T, f *archiveFixture) {
			f.uris = strings.ReplaceAll(f.uris, " compiler_2_amd64.deb ", " ../compiler_2_amd64.deb ")
		}},
		{"duplicate URI", "invalid or duplicate archive filename", func(t *testing.T, f *archiveFixture) { f.uris += f.uris }},
		{"malformed base", "malformed dpkg-query", func(t *testing.T, f *archiveFixture) { f.base = "libdemo 1 amd64 installed\n" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArchiveFixture(t)
			tc.change(t, &f)
			_, _, err := f.lock()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want refusal containing %q; got %v", tc.want, err)
			}
		})
	}
}

func TestArchiveURIsRequireStrongHashes(t *testing.T) {
	for _, text := range []string{"", "'https://archive.example/a.deb' a.deb 1 MD5Sum:" + strings.Repeat("a", 32), "'https://archive.example/a.deb' a.deb 1 SHA256:abc", "'https://user:secret@archive.example/a.deb' a.deb 1 SHA256:" + strings.Repeat("a", 64)} {
		if _, err := parseURIs(text); err == nil {
			t.Fatalf("accepted %q", text)
		}
	}
	data := sha512.Sum512([]byte("fixture"))
	text := "'https://archive.example/a.deb' a.deb 7 SHA512:" + hex.EncodeToString(data[:])
	if _, err := parseURIs(text); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveMetadataSpecialCases(t *testing.T) {
	t.Run("SHA512 and escaped URL", func(t *testing.T) {
		f := newArchiveFixture(t)
		data, err := os.ReadFile(filepath.Join(f.dir, "compiler_2_amd64.deb"))
		if err != nil {
			t.Fatal(err)
		}
		digest := sha512.Sum512(data)
		line := fmt.Sprintf("'https://archive.example/ubuntu/pool/%%63ompiler_2_amd64.deb' compiler_2_amd64.deb %d SHA512:%x", len(data), digest)
		f.uris = line + "\n" + strings.SplitN(f.uris, "\n", 2)[1]
		if _, _, err := f.lock(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("malformed removal", func(t *testing.T) {
		f := newArchiveFixture(t)
		f.simulation += "Remv \n"
		if _, _, err := f.lock(); err == nil || !strings.Contains(err.Error(), "malformed simulated removal") {
			t.Fatalf("malformed removal: %v", err)
		}
	})
}

func TestResolveRejectsDifferentBase(t *testing.T) {
	root, _ := originalInputFixture(t)
	if _, err := readInputs(root); err != nil {
		t.Fatalf("unchanged fixture refused: %v", err)
	}
	var stdout, stderr bytes.Buffer
	status := run(context.Background(), []string{
		"resolve", "-root", root, "-out", filepath.Join(root, "output"), "-base", "different-base",
		"-revision", "fixture", "-run-url", "https://ci.example/run/1",
	}, &stdout, &stderr)
	if status != 1 || !strings.Contains(stderr.String(), `resolve -base "different-base" does not match the independent pinned base`) {
		t.Fatalf("wrong base refusal: status=%d stderr=%q", status, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(root, "output")); !os.IsNotExist(err) {
		t.Fatalf("base mismatch reached resolution output: %v", err)
	}
}

func TestArchiveOutputReadyForUpload(t *testing.T) {
	t.Run("readable original archives only", func(t *testing.T) {
		f := newArchiveFixture(t)
		packages, _, err := f.lock()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range packages {
			if err := os.Chmod(filepath.Join(f.dir, filepath.Base(p.File)), 0640); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(f.dir, "lock"), nil, 0640); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(f.dir, "partial"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := prepareArchiveOutput(f.dir, packages); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(f.dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != len(packages) {
			t.Fatalf("bookkeeping remains in output: %v", entries)
		}
		for _, p := range packages {
			path := filepath.Join(f.dir, filepath.Base(p.File))
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0644 {
				t.Fatalf("%s is not runner-readable: %v", p.File, info.Mode())
			}
			id, err := identify(f.dir, filepath.Base(p.File))
			if err != nil {
				t.Fatal(err)
			}
			if id.SHA256 != p.SHA256 {
				t.Fatalf("%s bytes changed", p.File)
			}
		}
	})
	t.Run("nonempty partial is never discarded", func(t *testing.T) {
		f := newArchiveFixture(t)
		packages, _, err := f.lock()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(f.dir, "partial"), 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(f.dir, "partial/incomplete.deb")
		if err := os.WriteFile(path, []byte("incomplete"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := prepareArchiveOutput(f.dir, packages); err == nil || !strings.Contains(err.Error(), "remove apt partial") {
			t.Fatalf("incomplete partial cleanup: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "incomplete" {
			t.Fatalf("partial bytes lost: %q, %v", data, err)
		}
	})
}

func TestCommandDeadlineReportsCause(t *testing.T) {
	const marker = "resolver-deadline-child"
	if os.Args[len(os.Args)-1] == marker {
		time.Sleep(time.Minute)
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	ctx, cancel := context.WithTimeoutCause(context.Background(), 50*time.Millisecond, errResolutionLimit)
	defer cancel()
	r := recorder{out: out, stdout: io.Discard}
	_, err = r.command(ctx, "timeout.log", executable, "-test.run=^TestCommandDeadlineReportsCause$", "--", marker)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "15m0s internal limit") {
		t.Fatalf("command lost the resolution deadline: %v", err)
	}
	for _, path := range []string{"timeout.log", "timeout.log.stderr.log"} {
		if _, err := os.Stat(filepath.Join(out, path)); err != nil {
			t.Fatal(err)
		}
	}
}
