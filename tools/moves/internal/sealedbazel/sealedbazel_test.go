package sealedbazel

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPrepareCopiesDiskCacheAndLinksVendor(t *testing.T) {
	producer := t.TempDir()
	entries := map[string]string{
		"ac/aa/action-key":   "action result\n",
		"cas/bb/content-key": "cached output\n",
	}
	files := map[string]string{}
	files["repository-cache.txt"] = "content_addressable/sha256/repository/file\n"
	files["repository-cache/content_addressable/sha256/repository/file"] = "repository archive\n"
	files["vendor/repository/launcher"] = "vendor launcher\n"
	for path, content := range entries {
		files["disk-cache/"+path] = content
	}
	if err := write(producer, files); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(producer, "disk-cache", "cas", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	modified := time.Unix(1_700_000_000, 0)
	originals := map[string]os.FileInfo{}
	for path := range entries {
		source := filepath.Join(producer, "disk-cache", path)
		if err := os.Chtimes(source, modified, modified); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(source, 0o444); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(source)
		if err != nil {
			t.Fatal(err)
		}
		originals[path] = info
	}
	inputs := t.TempDir()
	for _, name := range []string{"disk-cache", "vendor"} {
		if err := os.Symlink(filepath.Join(producer, name), filepath.Join(inputs, name)); err != nil {
			t.Fatal(err)
		}
	}
	work := t.TempDir()
	if _, err := Prepare(work, Inputs{
		RepositoryCache: filepath.Join(producer, "repository-cache.txt"), CPUs: "1",
		DiskCache: filepath.Join(inputs, "disk-cache"), Vendor: filepath.Join(inputs, "vendor"),
	}); err != nil {
		t.Fatal(err)
	}
	for path, content := range entries {
		t.Run(path, func(t *testing.T) {
			private := filepath.Join(work, "disk-cache", path)
			info, err := os.Lstat(private)
			if err != nil {
				t.Fatal(err)
			}
			if !info.Mode().IsRegular() || os.SameFile(originals[path], info) {
				t.Fatalf("consumer cache entry %s has mode %s; want an independent regular file", path, info.Mode())
			}
			if info.Mode().Perm()&0o200 == 0 {
				t.Fatalf("consumer cache entry %s has mode %s; want owner-writable", path, info.Mode())
			}
			if data, err := os.ReadFile(private); err != nil || string(data) != content {
				t.Fatalf("consumer cache entry %s = %q, %v; want %q", path, data, err, content)
			}
			refreshed := modified.Add(time.Hour)
			if err := os.Chtimes(private, refreshed, refreshed); err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(private); err != nil || !info.ModTime().Equal(refreshed) {
				t.Fatalf("consumer cache entry %s did not retain its refreshed timestamp: %v, %v", path, info, err)
			}
			if err := os.WriteFile(private, []byte("consumer mutation\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(private); err != nil || string(data) != "consumer mutation\n" {
				t.Fatalf("consumer cache entry %s after mutation = %q, %v", path, data, err)
			}
			source := filepath.Join(producer, "disk-cache", path)
			if data, err := os.ReadFile(source); err != nil || string(data) != content {
				t.Fatalf("producer cache entry %s = %q, %v; want unchanged %q", path, data, err, content)
			}
			if info, err := os.Stat(source); err != nil || !info.ModTime().Equal(originals[path].ModTime()) || info.Mode() != originals[path].Mode() {
				t.Fatalf("producer cache entry %s changed its metadata: %v, %v; want %v", path, info, err, originals[path])
			}
		})
	}
	if info, err := os.Stat(filepath.Join(work, "disk-cache", "cas", "empty")); err != nil || !info.IsDir() {
		t.Fatalf("consumer cache lost its empty directory: %v, %v", info, err)
	}
	vendor := filepath.Join(work, "vendor", "repository", "launcher")
	if info, err := os.Lstat(vendor); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("consumer vendor entry is not a symlink: %v, %v", info, err)
	}
	consumerVendor, err := os.Stat(vendor)
	if err != nil {
		t.Fatal(err)
	}
	producerVendor, err := os.Stat(filepath.Join(producer, "vendor", "repository", "launcher"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(consumerVendor, producerVendor) {
		t.Fatal("consumer vendor entry does not refer to the producer file")
	}
}

func TestRemoveAllRemovesAReadOnlyOutputTree(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "work")
	locked := filepath.Join(dir, "output-base", "external", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "file"), nil, 0o444); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{locked, filepath.Dir(locked)} {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s after RemoveAll: %v, want it gone", dir, err)
	}
	if err := RemoveAll(dir); err != nil {
		t.Fatalf("RemoveAll of a directory that is gone: %v", err)
	}
}
