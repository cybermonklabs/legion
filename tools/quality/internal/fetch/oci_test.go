package fetch

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// cacheImage writes into cache, as Image leaves them, the manifest of a one-platform image for
// arch with no layers and its configuration and rootfs, and returns the manifest's digest and its
// size.
func cacheImage(t *testing.T, cache Cache, arch string) (string, int) {
	t.Helper()
	config := []byte(`{"architecture":"` + arch + `","os":"linux","config":{"Env":["A=` + arch + `"],"Entrypoint":["/bin/x"],"User":"guest"},"rootfs":{"type":"layers","diff_ids":[]}}`)
	manifest := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:%s","size":%d},"layers":[]}`,
		sha256Hex(config), len(config)))
	dir := filepath.Join(cache.Dir, "image", sha256Hex(manifest))
	if err := os.MkdirAll(filepath.Join(dir, "rootfs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), config, 0o644); err != nil {
		t.Fatal(err)
	}
	cacheManifest(t, cache, manifest)
	return "sha256:" + sha256Hex(manifest), len(manifest)
}

// cacheManifest writes raw where Image keeps a verified manifest or index, and returns its
// digest.
func cacheManifest(t *testing.T, cache Cache, raw []byte) string {
	t.Helper()
	p := filepath.Join(cache.Dir, "image", "manifest", sha256Hex(raw))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + sha256Hex(raw)
}

func TestImageCachedPlatform(t *testing.T) {
	useTransport(t, noNetwork{t})
	cache := Cache{Dir: t.TempDir()}
	amd64, amd64Size := cacheImage(t, cache, "amd64")
	arm64, arm64Size := cacheImage(t, cache, "arm64")
	index := cacheManifest(t, cache, []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[`+
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"%s","size":%d,"platform":{"os":"linux","architecture":"amd64"}},`+
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"%s","size":%d,"platform":{"os":"linux","architecture":"arm64","variant":"v8"}}]}`,
		amd64, amd64Size, arm64, arm64Size)))
	const repo = "ghcr.io/example/ci@"

	for platform, want := range map[string]string{"linux/amd64": amd64, "linux/arm64": arm64, "linux/arm64/v8": arm64} {
		rootfs, cfg, err := cache.Image(context.Background(), repo+index, platform)
		if err != nil {
			t.Fatalf("Image for %s: %v", platform, err)
		}
		if dir := filepath.Join(cache.Dir, "image", strings.TrimPrefix(want, "sha256:"), "rootfs"); rootfs != dir {
			t.Fatalf("Image for %s is %s, want %s", platform, rootfs, dir)
		}
		if arch := strings.Split(platform, "/")[1]; len(cfg.Env) != 1 || cfg.Env[0] != "A="+arch || cfg.User != "guest" || cfg.Entrypoint[0] != "/bin/x" {
			t.Fatalf("Image for %s has configuration %+v", platform, cfg)
		}
	}

	refusals := map[string]struct{ ref, platform string }{
		"a platform the index does not hold":    {repo + index, "linux/s390x"},
		"a single manifest of another platform": {repo + arm64, "linux/amd64"},
		"a registry read over plain HTTP":       {"localhost:5000/example/ci@" + index, "linux/amd64"},
		"a reference by tag":                    {"ghcr.io/example/ci:latest", "linux/amd64"},
		"a platform with no architecture":       {repo + index, "linux"},
	}
	for name, tc := range refusals {
		if rootfs, _, err := cache.Image(context.Background(), tc.ref, tc.platform); err == nil {
			t.Errorf("%s: Image = %s, want a refusal", name, rootfs)
		}
	}
}

// tarEntry is one entry of a hand-built layer: a regular file unless typ says otherwise.
type tarEntry struct {
	name, body, link string
	typ              byte
}

// layerOf is the uncompressed tar of entries, in their order.
func layerOf(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.link, Mode: 0o644}
		switch e.typ {
		case 0:
			h.Typeflag = tar.TypeReg
			h.Size = int64(len(e.body))
		case tar.TypeDir:
			h.Mode = 0o755
		case tar.TypeChar:
			h.Devmajor, h.Devminor = 1, 3
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatalf("write header %s: %v", e.name, err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := w.Write([]byte(e.body)); err != nil {
				t.Fatalf("write %s: %v", e.name, err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// applyAll applies layers in order to a new rootfs, the directory rootfs of a new temporary
// directory, with whiteouts, and then checks every link of it; it returns the rootfs and the
// first error.
func applyAll(t *testing.T, layers ...[]byte) (string, error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "rootfs")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, l := range layers {
		if err := applyLayer(root, bytes.NewReader(l), layerOptions{whiteouts: true}); err != nil {
			return dir, err
		}
	}
	return dir, checkLinks(root)
}

// tree lists every path under dir, a directory with a trailing slash.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			rel += "/"
		}
		paths = append(paths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	return paths
}

func TestImageWhiteoutsAndEscapes(t *testing.T) {
	t.Run("a later whiteout deletes a lower file and a lower directory", func(t *testing.T) {
		dir, err := applyAll(t,
			layerOf(t,
				tarEntry{name: "a/", typ: tar.TypeDir},
				tarEntry{name: "a/f", body: "1"},
				tarEntry{name: "a/g", body: "2"},
				tarEntry{name: "b", body: "3"},
				tarEntry{name: "d/x/y", body: "4"},
			),
			layerOf(t,
				tarEntry{name: "a/.wh.f"},
				tarEntry{name: ".wh.d"},
			),
		)
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		got := strings.Join(tree(t, dir), " ")
		if want := "a/ a/g b"; got != want {
			t.Fatalf("rootfs holds %q, want %q", got, want)
		}
	})

	t.Run("an opaque directory hides every lower entry and keeps its own layer's", func(t *testing.T) {
		dir, err := applyAll(t,
			layerOf(t,
				tarEntry{name: "o/", typ: tar.TypeDir},
				tarEntry{name: "o/old", body: "x"},
				tarEntry{name: "o/sub/deep", body: "y"},
				tarEntry{name: "keep", body: "z"},
			),
			layerOf(t,
				tarEntry{name: "o/new", body: "n"},
				tarEntry{name: "o/.wh..wh..opq"},
				tarEntry{name: "o/sub/kept", body: "k"},
			),
		)
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		got := strings.Join(tree(t, dir), " ")
		if want := "keep o/ o/new o/sub/ o/sub/kept"; got != want {
			t.Fatalf("rootfs holds %q, want %q", got, want)
		}
	})

	t.Run("links inside the rootfs are kept, an absolute one made relative, a device skipped", func(t *testing.T) {
		dir, err := applyAll(t, layerOf(t,
			tarEntry{name: "opt/tool/bin/tool", body: "#!tool"},
			tarEntry{name: "usr/bin/tool", typ: tar.TypeSymlink, link: "/opt/tool/bin/tool"},
			tarEntry{name: "usr/lib/rel", typ: tar.TypeSymlink, link: "../bin/tool"},
			tarEntry{name: "hard", typ: tar.TypeLink, link: "opt/tool/bin/tool"},
			tarEntry{name: "dev/null", typ: tar.TypeChar},
		))
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		target, err := os.Readlink(filepath.Join(dir, "usr/bin/tool"))
		if err != nil || target != "../../opt/tool/bin/tool" {
			t.Fatalf("usr/bin/tool links to %q (%v), want ../../opt/tool/bin/tool", target, err)
		}
		for _, p := range []string{"usr/bin/tool", "usr/lib/rel", "hard"} {
			body, err := os.ReadFile(filepath.Join(dir, p))
			if err != nil || string(body) != "#!tool" {
				t.Fatalf("%s reads %q (%v), want the tool's bytes", p, body, err)
			}
		}
		if _, err := os.Lstat(filepath.Join(dir, "dev/null")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the device node dev/null was made (%v), want it skipped", err)
		}
	})

	escapes := []struct {
		name   string
		layers [][]byte
		names  string
	}{
		{"a path with a parent step", [][]byte{layerOf(t, tarEntry{name: "../evil", body: "x"})}, "../evil"},
		{"a path that climbs back out", [][]byte{layerOf(t, tarEntry{name: "a/../../evil", body: "x"})}, "a/../../evil"},
		// os.Root would write this one inside the rootfs; a name that steps with .. is refused
		// whatever it lands on, since a layer has no reason to write one.
		{"a path that steps up and back in", [][]byte{layerOf(t,
			tarEntry{name: "a/", typ: tar.TypeDir},
			tarEntry{name: "a/../b", body: "x"})}, "a/../b"},
		{"a symlink above the rootfs", [][]byte{layerOf(t, tarEntry{name: "l", typ: tar.TypeSymlink, link: "../outside"})}, "l"},
		{"a symlink that climbs out of a subdirectory", [][]byte{layerOf(t,
			tarEntry{name: "a/b/", typ: tar.TypeDir},
			tarEntry{name: "a/b/l", typ: tar.TypeSymlink, link: "../../../etc"})}, "a/b/l"},
		{"a hardlink above the rootfs", [][]byte{layerOf(t, tarEntry{name: "h", typ: tar.TypeLink, link: "../outside"})}, "h"},
		{"a symlink that escapes through another symlink", [][]byte{layerOf(t,
			tarEntry{name: "s", typ: tar.TypeSymlink, link: "."},
			tarEntry{name: "l", typ: tar.TypeSymlink, link: "s/../x"})}, "l"},
		{"a symlink a later layer makes escape", [][]byte{
			layerOf(t,
				tarEntry{name: "d/", typ: tar.TypeDir},
				tarEntry{name: "p", typ: tar.TypeSymlink, link: "d/.."}),
			layerOf(t, tarEntry{name: "d", typ: tar.TypeSymlink, link: "."}),
		}, "p"},
		{"a file written through a symlink that escapes", [][]byte{
			layerOf(t,
				tarEntry{name: "d/", typ: tar.TypeDir},
				tarEntry{name: "p", typ: tar.TypeSymlink, link: "d/.."}),
			layerOf(t,
				tarEntry{name: "d", typ: tar.TypeSymlink, link: "."},
				tarEntry{name: "p/x", body: "x"}),
		}, "p/x"},
	}
	for _, tc := range escapes {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			dir, err := applyAll(t, tc.layers...)
			if err == nil {
				t.Fatalf("apply accepted it; rootfs holds %q", tree(t, dir))
			}
			if !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("the refusal %q does not name %s", err, tc.names)
			}
			for _, p := range tree(t, filepath.Dir(dir)) {
				if !strings.HasPrefix(p, "rootfs/") {
					t.Fatalf("%s was written beside the rootfs, outside it", p)
				}
			}
		})
	}
}
