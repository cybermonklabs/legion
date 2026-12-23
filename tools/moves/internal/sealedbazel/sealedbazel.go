// Package sealedbazel gives a test a nested Bazel that reads no network, as a carry's
// bazel_format runs it: bazel, buildozer and buildifier first on PATH, and a HOME whose .bazelrc
// gives every Bazel command a declared repository cache and Go module tree and turns its downloads
// off. repository_cache.bzl, beside it, makes that repository cache in a repository rule from a
// tree's pins.
package sealedbazel

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Inputs are the declared inputs of a sealed nested Bazel, each a path the test reads.
type Inputs struct {
	// Bazel, Buildozer and Buildifier are the programs bazel_format runs. An empty one is left off
	// PATH, so bazel_format refuses its map naming that program (no-bazel-tool).
	Bazel, Buildozer, Buildifier string
	// RepositoryCache is the listing of a declared repository cache, repository-cache.txt, whose
	// files are under repository-cache/ beside it (repository_cache.bzl).
	RepositoryCache string
	// Modules is the GOPROXY=file:// tree of the module versions the nested Bazel's go_repository
	// rules read (bazel/go/module_proxy.bzl, mode sums).
	Modules string
	// CPUs is the CPUs a nested build hands its actions.
	CPUs string
}

// Setup gives the rest of the test, under work, the sealed nested Bazel of in: its programs first
// on PATH under their own names, and a HOME whose .bazelrc names a copy of its repository
// cache, which Bazel may write, and its module tree, turns downloads off, and holds a build to
// in.CPUs and to a disk cache under work. It returns that copy of the repository cache, which
// holds in's files alone until a download adds one (Cached).
func Setup(t *testing.T, work string, in Inputs) string {
	t.Helper()
	cache := filepath.Join(work, "repository-cache")
	copyRepositoryCache(t, in.RepositoryCache, cache)
	tools := filepath.Join(work, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, program := range map[string]string{"bazel": in.Bazel, "buildozer": in.Buildozer, "buildifier": in.Buildifier} {
		if program == "" {
			continue
		}
		if err := os.Symlink(program, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	// A tree's @bun_deps runs bun install against npm's registry. No Go target reads an npm
	// package, and a query loads the repository only for the package.json label of the tree's
	// Bun tests, so a repository that exports that one file stands in.
	bunDeps := filepath.Join(work, "bun-deps")
	write(t, bunDeps, map[string]string{
		"REPO.bazel":   "",
		"BUILD.bazel":  "exports_files([\"package.json\"], visibility = [\"//visibility:public\"])\n",
		"package.json": "{}\n",
	})
	// A tree's go_sdk.nogo names an analyzer built from the tree's own packages, which a fixture's
	// tree lacks, and rules_go resolves it for every Go rule. Gazelle runs no analyzer, so the
	// repository that names it holds rules_go's default in its place.
	nogo := filepath.Join(work, "nogo")
	write(t, nogo, map[string]string{
		"REPO.bazel":  "",
		"BUILD.bazel": "alias(name = \"nogo\", actual = \"@@rules_go+//:default_nogo\", visibility = [\"//visibility:public\"])\n\nexports_files([\"scope.bzl\"], visibility = [\"//visibility:public\"])\n",
		"scope.bzl":   "INCLUDES = []\nEXCLUDES = []\n",
	})
	home := filepath.Join(work, "home")
	write(t, home, map[string]string{".bazelrc": strings.Join([]string{
		"startup --host_jvm_args=-Xmx3g",
		"common --repository_cache=" + cache,
		"common --repo_env=GOPROXY=file://" + in.Modules,
		"common --repo_env=GOSUMDB=off",
		"common --override_repository=bun_deps=" + bunDeps,
		"common --override_repository=rules_go++go_sdk+io_bazel_rules_nogo=" + nogo,
		// A download the cache cannot answer fails, naming its URL, also where the network is
		// open.
		"common --repository_disable_download",
		// http_archive keys a download in the repository cache by its URLs as well as by its
		// digest, unless this variable is 0 (@bazel_tools//tools/build_defs/repo:cache.bzl,
		// get_default_canonical_id), and the declared cache holds each file by its digest alone.
		"common --repo_env=BAZEL_HTTP_RULES_URLS_AS_DEFAULT_CANONICAL_ID=0",
		"build --local_resources=cpu=" + in.CPUs,
		// bazel_format runs Gazelle in a scratch checkout of its own, as tools/moves/README.md
		// says, whose Bazel then reuses the Gazelle an earlier checkout built.
		"build --disk_cache=" + filepath.Join(work, "disk-cache"),
		"",
	}, "\n")})
	t.Setenv("HOME", home)
	return cache
}

// copyRepositoryCache copies each file the listing names, a path under the declared repository
// cache beside it, into dir.
func copyRepositoryCache(t *testing.T, listing, dir string) {
	t.Helper()
	raw, err := os.ReadFile(listing)
	if err != nil {
		t.Fatal(err)
	}
	files := strings.Fields(string(raw))
	if len(files) == 0 {
		t.Fatalf("the repository cache's listing %s names no file", listing)
	}
	declared := filepath.Join(filepath.Dir(listing), "repository-cache")
	for _, p := range files {
		if err := copyFile(filepath.Join(declared, filepath.FromSlash(p)), filepath.Join(dir, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Cached lists the files of the repository cache's content-addressed store, each by its path
// there: a download adds one.
func Cached(t *testing.T, cache string) []string {
	t.Helper()
	var files []string
	store := filepath.Join(cache, "content_addressable")
	err := filepath.WalkDir(store, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, strings.TrimPrefix(p, store+string(filepath.Separator)))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// Unpack unpacks the tar archive at archive, gzipped where its first bytes say so, into dir, with
// each file's mode.
func Unpack(t *testing.T, archive, dir string) {
	t.Helper()
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	buffered := bufio.NewReader(file)
	var stream io.Reader = buffered
	if magic, err := buffered.Peek(2); err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		if stream, err = gzip.NewReader(buffered); err != nil {
			t.Fatalf("read %s: %v", archive, err)
		}
	}
	reader := tar.NewReader(stream)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("read %s: %v", archive, err)
		}
		target := filepath.Join(dir, filepath.FromSlash(header.Name))
		if !strings.HasPrefix(target, dir+string(filepath.Separator)) {
			t.Fatalf("%s holds %q, outside the directory it unpacks into", archive, header.Name)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			var data []byte
			if data, err = io.ReadAll(reader); err == nil {
				if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
					err = os.WriteFile(target, data, header.FileInfo().Mode().Perm()|0o200)
				}
			}
		default:
			err = fmt.Errorf("%s holds %q of type %c, which is no file or directory", archive, header.Name, header.Typeflag)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}
