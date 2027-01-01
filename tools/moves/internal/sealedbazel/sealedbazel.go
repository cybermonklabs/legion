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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Inputs are the declared inputs of a sealed nested Bazel, each a path the test reads.
type Inputs struct {
	Bazel, Buildozer, Buildifier string
	RepositoryCache              string
	Modules                      string
	CPUs                         string
	DiskCache                    string
	Vendor                       string
}

// Sealed is a prepared sealed nested Bazel: the copy of its repository cache, which Bazel may
// write, and the PATH and HOME its commands run with.
type Sealed struct {
	RepositoryCache, Path, Home string
}

// Prepare writes under work the sealed nested Bazel of in: its programs under their own names in a
// directory that Path puts first, and a Home whose .bazelrc names a copy of its repository cache
// and its module tree, turns downloads off, and holds a build to in.CPUs and to a disk cache under
// work, with writable copies of in.DiskCache's files where in names one. Where in names a Vendor
// directory, every command takes the repositories it holds from a linked copy of it.
func Prepare(work string, in Inputs) (Sealed, error) {
	cache := filepath.Join(work, "repository-cache")
	if err := copyRepositoryCache(in.RepositoryCache, cache); err != nil {
		return Sealed{}, err
	}
	tools := filepath.Join(work, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		return Sealed{}, err
	}
	for name, program := range map[string]string{"bazel": in.Bazel, "buildozer": in.Buildozer, "buildifier": in.Buildifier} {
		if program == "" {
			continue
		}
		if err := os.Symlink(program, filepath.Join(tools, name)); err != nil {
			return Sealed{}, err
		}
	}
	bunDeps := filepath.Join(work, "bun-deps")
	if err := write(bunDeps, map[string]string{
		"REPO.bazel":   "",
		"BUILD.bazel":  "exports_files([\"package.json\"], visibility = [\"//visibility:public\"])\n",
		"package.json": "{}\n",
	}); err != nil {
		return Sealed{}, err
	}
	nogo := filepath.Join(work, "nogo")
	if err := write(nogo, map[string]string{
		"REPO.bazel":  "",
		"BUILD.bazel": "alias(name = \"nogo\", actual = \"@@rules_go+//:default_nogo\", visibility = [\"//visibility:public\"])\n\nexports_files([\"scope.bzl\"], visibility = [\"//visibility:public\"])\n",
		"scope.bzl":   "INCLUDES = []\nEXCLUDES = []\n",
	}); err != nil {
		return Sealed{}, err
	}
	if in.DiskCache != "" {
		root, err := filepath.EvalSymlinks(in.DiskCache)
		if err != nil {
			return Sealed{}, err
		}
		if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			dst := filepath.Join(work, "disk-cache", rel)
			if d.IsDir() {
				return os.MkdirAll(dst, 0o755)
			}
			return copyFile(p, dst)
		}); err != nil {
			return Sealed{}, err
		}
	}
	rc := []string{
		"startup --host_jvm_args=-Xmx3g",
		"common --repository_cache=" + cache,
		"common --repo_env=GOPROXY=file://" + in.Modules,
		"common --repo_env=GOSUMDB=off",
		"common --override_repository=bun_deps=" + bunDeps,
		"common --override_repository=rules_go++go_sdk+io_bazel_rules_nogo=" + nogo,
		"common --repository_disable_download",
		"common --repo_env=BAZEL_HTTP_RULES_URLS_AS_DEFAULT_CANONICAL_ID=0",
		"build --local_resources=cpu=" + in.CPUs,
		"build --disk_cache=" + filepath.Join(work, "disk-cache"),
	}
	if in.Vendor != "" {
		vendor := filepath.Join(work, "vendor")
		if err := linkTree(in.Vendor, vendor); err != nil {
			return Sealed{}, err
		}
		rc = append(rc, "common --vendor_dir="+vendor)
	}
	home := filepath.Join(work, "home")
	if err := write(home, map[string]string{".bazelrc": strings.Join(append(rc, ""), "\n")}); err != nil {
		return Sealed{}, err
	}
	return Sealed{RepositoryCache: cache, Path: tools + string(os.PathListSeparator) + os.Getenv("PATH"), Home: home}, nil
}

// Setup gives the rest of the test, under work, the sealed nested Bazel of in (Prepare), on its
// PATH and as its HOME. It returns the copy of the repository cache, which holds in's files alone
// until a download adds one (Cached).
func Setup(t *testing.T, work string, in Inputs) string {
	t.Helper()
	sealed, err := Prepare(work, in)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", sealed.Path)
	t.Setenv("HOME", sealed.Home)
	return sealed.RepositoryCache
}

func copyRepositoryCache(listing, dir string) error {
	raw, err := os.ReadFile(listing)
	if err != nil {
		return err
	}
	files := strings.Fields(string(raw))
	if len(files) == 0 {
		return fmt.Errorf("the repository cache's listing %s names no file", listing)
	}
	declared := filepath.Join(filepath.Dir(listing), "repository-cache")
	for _, p := range files {
		if err := copyFile(filepath.Join(declared, filepath.FromSlash(p)), filepath.Join(dir, filepath.FromSlash(p))); err != nil {
			return err
		}
	}
	return nil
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

func write(dir string, files map[string]string) error {
	for p, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func linkTree(src, dir string) error {
	root, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dir, rel), 0o755)
		}
		return os.Symlink(p, filepath.Join(dir, rel))
	})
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
func Unpack(archive, dir string) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	buffered := bufio.NewReader(file)
	var stream io.Reader = buffered
	if magic, err := buffered.Peek(2); err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		if stream, err = gzip.NewReader(buffered); err != nil {
			return fmt.Errorf("read %s: %w", archive, err)
		}
	}
	reader := tar.NewReader(stream)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", archive, err)
		}
		target := filepath.Join(dir, filepath.FromSlash(header.Name))
		if !strings.HasPrefix(target, dir+string(filepath.Separator)) {
			return fmt.Errorf("%s holds %q, outside the directory it unpacks into", archive, header.Name)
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
			return err
		}
	}
}

// RemoveAll removes dir as os.RemoveAll does. Where that fails, as it does on the read-only output
// tree a nested Bazel leaves when its clean --expunge did not run, it makes every directory under
// dir writable and removes dir again.
func RemoveAll(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	walked := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			err = os.Chmod(p, 0o755)
		}
		return err
	})
	if errors.Is(walked, fs.ErrNotExist) {
		walked = nil
	}
	return errors.Join(walked, os.RemoveAll(dir))
}
